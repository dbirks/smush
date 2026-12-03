import CryptoKit
import Foundation

public struct SyncAppOutcome: Sendable, Equatable {
    public enum Status: Sendable, Equatable {
        case upToDate(generation: Int)
        case activated(generation: Int)
        case rolledBack(failedGeneration: Int, activeGeneration: Int, reason: String)
        case failed(reason: String)
        case skippedStale(sequence: Int)
    }

    public let appId: String
    public let appUuid: String
    public let sequence: Int
    public let status: Status

    public init(appId: String, appUuid: String, sequence: Int, status: Status) {
        self.appId = appId
        self.appUuid = appUuid
        self.sequence = sequence
        self.status = status
    }
}

public struct SyncReport: Sendable, Equatable {
    public let serverId: String
    public let serverTime: String
    public let apps: [SyncAppOutcome]

    public init(serverId: String, serverTime: String, apps: [SyncAppOutcome]) {
        self.serverId = serverId
        self.serverTime = serverTime
        self.apps = apps
    }
}

public actor SyncService {
    private let apiClient: APIClient
    private let serverStore: ServerStore
    private let releaseCache: ReleaseCache
    private let deviceKey: DeviceKey?
    private let tokenCoordinator: TokenRefreshCoordinator
    private let profile: TreeProfile
    private let bootTimeout: Duration
    private let outbox: Outbox?
    private let outboxSender: OutboxReplaySender?
    private let nowProvider: @Sendable () -> Date

    public init(
        apiClient: APIClient,
        serverStore: ServerStore,
        releaseCache: ReleaseCache,
        deviceKey: DeviceKey?,
        tokenCoordinator: TokenRefreshCoordinator = TokenRefreshCoordinator(),
        profile: TreeProfile,
        bootTimeout: Duration = ReleaseCache.defaultBootTimeout,
        outbox: Outbox? = nil,
        outboxSender: OutboxReplaySender? = nil,
        nowProvider: @escaping @Sendable () -> Date = { Date() }
    ) {
        self.apiClient = apiClient
        self.serverStore = serverStore
        self.releaseCache = releaseCache
        self.deviceKey = deviceKey
        self.tokenCoordinator = tokenCoordinator
        self.profile = profile
        self.bootTimeout = bootTimeout
        self.outbox = outbox
        self.outboxSender = outboxSender
        self.nowProvider = nowProvider
    }

    public func syncAll(
        instanceProvider: @MainActor @Sendable (String) -> AppInstance,
        activeAppId: @MainActor @Sendable () -> String?,
        bootTimeout: Duration? = nil
    ) async throws -> SyncReport {
        let effectiveBootTimeout = bootTimeout ?? self.bootTimeout
        guard let deviceKey else {
            throw DeviceKeyError.persistenceUnavailable("Persistent device identity key is unavailable")
        }

        let sync = try await tokenCoordinator.executeWithRefresh(
            apiClient: apiClient,
            serverStore: serverStore,
            key: deviceKey
        ) { [apiClient, deviceKey] baseURL, accessToken in
            try await apiClient.syncDevice(baseURL: baseURL, key: deviceKey, accessToken: accessToken)
        }

        guard var session = try await serverStore.load() else {
            throw APIClientError.unauthenticated("Not paired with a server")
        }

        // Apply any authenticated signing-key rotation chain before trusting new keys (A-03, NATIVE-007).
        let currentNow = nowProvider()
        if !sync.rotations.isEmpty {
            let rotatedTrustKeys = try ReleaseVerifier.applyRotationChain(
                sync.rotations,
                to: session.trustKeys,
                now: currentNow
            )
            session.trustKeys = rotatedTrustKeys
            try await serverStore.save(session)
        }

        // Verify strictly against the pinned trust root (enrollment + verified rotations).
        let trustedKeys = try ReleaseVerifier.pinnedKeyMap(pinned: session.trustKeys)
        guard !trustedKeys.isEmpty else {
            throw ReleaseVerificationError.untrustedKey(keyId: "no-pinned-trust-root")
        }

        let targetName = profile == .watch ? "watchos" : "ios"
        let deviceId = session.deviceId ?? "local-device"
        let outboxPairing = OutboxPairing(serverId: sync.serverId, deviceId: deviceId)
        var outcomes: [SyncAppOutcome] = []
        var syncedAppIds: Set<String> = []
        var seenBrokers: [ObjectIdentifier: CapabilityBroker] = [:]
        var reconciledGrants: [String: Set<String>] = [:]
        var appUuidsByAppId: [String: String] = [:]

        for app in sync.apps {
            syncedAppIds.insert(app.appId)
            appUuidsByAppId[app.appId] = app.appUuid

            // Always process and persist grants independently of deployment state (NATIVE-001).
            let granted = Self.parseGrants(
                from: sync.grants,
                appId: app.appId,
                appUuid: app.appUuid,
                deviceId: deviceId,
                now: currentNow
            )
            try await releaseCache.setGrants(granted, for: app.appId)
            let appInstance = await instanceProvider(app.appId)
            let grantedSet = Set(granted)
            reconciledGrants[app.appId] = grantedSet
            let broker = await MainActor.run {
                appInstance.updateGrantedCapabilities(grantedSet)
                return appInstance.broker
            }
            seenBrokers[ObjectIdentifier(broker)] = broker
            await broker.setReleaseCache(releaseCache)
            await broker.setGrants(grantedSet, for: app.appId)
            await broker.setPairing(outboxPairing)

            let existingState = try? await releaseCache.state(for: app.appId)
            if let existingState {
                if app.deployment.sequence < existingState.highestSeenSequence {
                    outcomes.append(SyncAppOutcome(
                        appId: app.appId,
                        appUuid: app.appUuid,
                        sequence: app.deployment.sequence,
                        status: .skippedStale(sequence: app.deployment.sequence)
                    ))
                    continue
                }
                if app.deployment.sequence == existingState.highestSeenSequence,
                   existingState.currentGeneration == app.deployment.desiredGeneration,
                   existingState.bootAttempt?.status == .healthy {
                    if let config = app.config { try? await releaseCache.updateConfig(config, for: app.appId) }
                    outcomes.append(SyncAppOutcome(
                        appId: app.appId,
                        appUuid: app.appUuid,
                        sequence: app.deployment.sequence,
                        status: .upToDate(generation: app.deployment.desiredGeneration)
                    ))
                    continue
                }
                if app.deployment.sequence == existingState.highestSeenSequence,
                   let priorFailure = existingState.failedGenerations[app.deployment.desiredGeneration] {
                    if let activeGen = existingState.currentGeneration {
                        outcomes.append(SyncAppOutcome(
                            appId: app.appId,
                            appUuid: app.appUuid,
                            sequence: app.deployment.sequence,
                            status: .rolledBack(
                                failedGeneration: app.deployment.desiredGeneration,
                                activeGeneration: activeGen,
                                reason: priorFailure
                            )
                        ))
                    } else {
                        outcomes.append(SyncAppOutcome(
                            appId: app.appId,
                            appUuid: app.appUuid,
                            sequence: app.deployment.sequence,
                            status: .failed(reason: priorFailure)
                        ))
                    }
                    continue
                }
            }

            guard let release = app.release else {
                continue
            }
            let releaseHash = ReleaseCache.releaseFingerprint(for: release)

            var ackMachine = AckStateMachine(appUuid: app.appUuid, sequence: app.deployment.sequence)
            let observedBefore = existingState?.currentGeneration
            var didStartActivating = false
            var bootReport: ReleaseCache.BootReport?

            do {
                let downloadingAck = try ackMachine.transition(
                    to: .downloading,
                    observedGeneration: observedBefore,
                    detail: "Downloading generation \(app.deployment.desiredGeneration)"
                )
                try await sendAck(downloadingAck, deviceKey: deviceKey)

                // Verify Ed25519 signature over raw UTF-8 manifest bytes BEFORE parsing or downloading objects (A-03).
                let manifest = try ReleaseVerifier.verify(
                    signedRelease: release,
                    trustedKeys: trustedKeys,
                    expectedTarget: targetName
                )
                guard manifest.appId == app.appId else {
                    throw ReleaseVerificationError.invalidManifestFields(
                        "manifest appId '\(manifest.appId)' does not match sync appId '\(app.appId)'"
                    )
                }
                guard manifest.appUuid.caseInsensitiveCompare(app.appUuid) == .orderedSame else {
                    throw ReleaseVerificationError.invalidManifestFields(
                        "manifest appUuid '\(manifest.appUuid)' does not match sync appUuid '\(app.appUuid)'"
                    )
                }
                guard manifest.generation == app.deployment.desiredGeneration else {
                    throw ReleaseVerificationError.invalidManifestFields(
                        "manifest generation \(manifest.generation) does not match desiredGeneration \(app.deployment.desiredGeneration)"
                    )
                }

                // Download entry + verified asset objects only (skip backend objects).
                var requiredHashes: [(hash: String, maxBytes: Int)] = [
                    (manifest.entryObject, Int(manifest.entryBytes))
                ]
                for asset in manifest.assets {
                    requiredHashes.append((asset.hash, Int(asset.bytes)))
                }

                var downloadedObjects: [String: Data] = [:]
                for item in requiredHashes where downloadedObjects[item.hash] == nil {
                    let data = try await tokenCoordinator.executeWithRefresh(
                        apiClient: apiClient,
                        serverStore: serverStore,
                        key: deviceKey
                    ) { [apiClient, deviceKey] baseURL, accessToken in
                        try await apiClient.downloadObject(
                            baseURL: baseURL,
                            key: deviceKey,
                            accessToken: accessToken,
                            hash: item.hash,
                            maxBytes: max(1, item.maxBytes)
                        )
                    }
                    downloadedObjects[item.hash] = data
                }

                let activatingAck = try ackMachine.transition(
                    to: .activating,
                    observedGeneration: observedBefore,
                    detail: "Staging and activating generation \(manifest.generation)"
                )
                try await sendAck(activatingAck, deviceKey: deviceKey)
                didStartActivating = true

                try await releaseCache.stageAndActivate(
                    signedRelease: release,
                    objects: downloadedObjects,
                    trustedKeys: trustedKeys,
                    expectedTarget: targetName,
                    allowSameOrLowerGeneration: app.deployment.isRollback,
                    sequence: app.deployment.sequence,
                    isRollback: app.deployment.isRollback,
                    appUuid: app.appUuid,
                    displayName: app.name,
                    isLauncher: app.isLauncher,
                    grantedCapabilities: granted
                )

                // The staged manifest is now current; validate and persist before guest startup.
                if let config = app.config { try? await releaseCache.updateConfig(config, for: app.appId) }

                bootReport = try await releaseCache.bootWithWatchdogReport(
                    appId: app.appId,
                    into: appInstance,
                    profile: profile,
                    deviceId: deviceId,
                    serverId: sync.serverId,
                    bootTimeout: effectiveBootTimeout,
                    trustedKeys: trustedKeys
                )
            } catch {
                let reason = error.localizedDescription
                let isAuthOrCancel = (error is CancellationError)
                    || ((error as? APIClientError)?.isUnauthenticated == true)
                let isPermanentFailure = Self.isPermanentActivationFailure(error)
                let canRollbackToPrevious = !isAuthOrCancel
                    && (didStartActivating || isPermanentFailure)
                    && observedBefore != nil
                    && observedBefore != app.deployment.desiredGeneration

                if canRollbackToPrevious,
                   let restored = try? await releaseCache.restoreActiveGenerationAfterStagingFailure(
                       appId: app.appId,
                       failedGeneration: app.deployment.desiredGeneration,
                       failureReason: reason,
                       sequence: app.deployment.sequence,
                       releaseHash: releaseHash,
                       recordFailure: isPermanentFailure,
                       into: appInstance,
                       profile: profile,
                       deviceId: deviceId,
                       serverId: sync.serverId,
                       trustedKeys: trustedKeys
                   ) {
                    let currentlyActive = await activeAppId()
                    if currentlyActive != nil && currentlyActive != app.appId {
                        await MainActor.run {
                            appInstance.sendLifecycle(.suspend)
                        }
                    }
                    if let failedAck = try? ackMachine.transition(
                        to: .failed,
                        observedGeneration: app.deployment.desiredGeneration,
                        detail: reason
                    ) {
                        try? await sendAck(failedAck, deviceKey: deviceKey)
                    }
                    if let rolledBackAck = try? ackMachine.transition(
                        to: .rolledBack,
                        observedGeneration: restored.manifest.generation,
                        detail: "Rolled back locally to generation \(restored.manifest.generation): \(reason)"
                    ) {
                        try? await sendAck(rolledBackAck, deviceKey: deviceKey)
                    }
                    outcomes.append(SyncAppOutcome(
                        appId: app.appId,
                        appUuid: app.appUuid,
                        sequence: app.deployment.sequence,
                        status: .rolledBack(
                            failedGeneration: app.deployment.desiredGeneration,
                            activeGeneration: restored.manifest.generation,
                            reason: reason
                        )
                    ))
                    continue
                }

                if isPermanentFailure && !isAuthOrCancel {
                    try? await releaseCache.recordPermanentFailure(
                        appId: app.appId,
                        failedGeneration: app.deployment.desiredGeneration,
                        failureReason: reason,
                        sequence: app.deployment.sequence,
                        releaseHash: releaseHash,
                        appUuid: app.appUuid,
                        displayName: app.name,
                        isLauncher: app.isLauncher
                    )
                }

                if let failedAck = try? ackMachine.transition(
                    to: .failed,
                    observedGeneration: app.deployment.desiredGeneration,
                    detail: reason
                ) {
                    try? await sendAck(failedAck, deviceKey: deviceKey)
                }
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .failed(reason: reason)
                ))
                continue
            }

            guard let report = bootReport else { continue }

            let currentlyActive = await activeAppId()
            if currentlyActive != nil && currentlyActive != app.appId {
                await MainActor.run {
                    appInstance.sendLifecycle(.suspend)
                }
            }

            switch report.outcome {
            case .healthy(let cached):
                if let healthyAck = try? ackMachine.transition(
                    to: .healthy,
                    observedGeneration: cached.manifest.generation,
                    detail: "Healthy on generation \(cached.manifest.generation)"
                ) {
                    try? await sendAck(healthyAck, deviceKey: deviceKey)
                }
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .activated(generation: cached.manifest.generation)
                ))

            case .rolledBack(let failedGen, let reason, let fallback):
                if let failedAck = try? ackMachine.transition(
                    to: .failed,
                    observedGeneration: failedGen,
                    detail: reason
                ) {
                    try? await sendAck(failedAck, deviceKey: deviceKey)
                }
                if let rolledBackAck = try? ackMachine.transition(
                    to: .rolledBack,
                    observedGeneration: fallback.manifest.generation,
                    detail: "Rolled back locally to generation \(fallback.manifest.generation): \(reason)"
                ) {
                    try? await sendAck(rolledBackAck, deviceKey: deviceKey)
                }
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .rolledBack(
                        failedGeneration: failedGen,
                        activeGeneration: fallback.manifest.generation,
                        reason: reason
                    )
                ))

            case .failed(let failedGen, let reason):
                if let failedAck = try? ackMachine.transition(
                    to: .failed,
                    observedGeneration: failedGen,
                    detail: reason
                ) {
                    try? await sendAck(failedAck, deviceKey: deviceKey)
                }
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .failed(reason: reason)
                ))

            case .none:
                if let failedAck = try? ackMachine.transition(
                    to: .failed,
                    observedGeneration: app.deployment.desiredGeneration,
                    detail: "No runnable release after activation"
                ) {
                    try? await sendAck(failedAck, deviceKey: deviceKey)
                }
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .failed(reason: "No runnable release after activation")
                ))
            }
        }

        // Ensure cached apps omitted from sync.apps also have their grants reconciled (default deny).
        for cachedAppId in await releaseCache.listCachedApps() where !syncedAppIds.contains(cachedAppId) {
            let cachedUuid = (try? await releaseCache.state(for: cachedAppId))?.appUuid ?? ""
            if !cachedUuid.isEmpty {
                appUuidsByAppId[cachedAppId] = cachedUuid
            }
            let granted = Self.parseGrants(
                from: sync.grants,
                appId: cachedAppId,
                appUuid: cachedUuid,
                deviceId: deviceId,
                now: currentNow
            )
            try? await releaseCache.setGrants(granted, for: cachedAppId)
            let appInstance = await instanceProvider(cachedAppId)
            let grantedSet = Set(granted)
            reconciledGrants[cachedAppId] = grantedSet
            let broker = await MainActor.run {
                appInstance.updateGrantedCapabilities(grantedSet)
                return appInstance.broker
            }
            seenBrokers[ObjectIdentifier(broker)] = broker
            await broker.setReleaseCache(releaseCache)
            await broker.setGrants(grantedSet, for: cachedAppId)
            await broker.setPairing(outboxPairing)
        }

        // Flush durable outbox entries after releases and grants are reconciled (J-02, NATIVE-007).
        var targetOutboxes: [ObjectIdentifier: Outbox] = [:]
        if let outbox {
            targetOutboxes[ObjectIdentifier(outbox)] = outbox
        }
        for broker in seenBrokers.values {
            if let brokerOutbox = try? await broker.configuredOutbox() {
                targetOutboxes[ObjectIdentifier(brokerOutbox)] = brokerOutbox
            }
        }
        await flushOutboxes(
            Array(targetOutboxes.values),
            pairing: outboxPairing,
            syncGrants: sync.grants,
            knownGrants: reconciledGrants,
            appUuidsByAppId: appUuidsByAppId,
            now: currentNow,
            deviceKey: deviceKey
        )

        return SyncReport(serverId: sync.serverId, serverTime: sync.serverTime, apps: outcomes)
    }

    private func flushOutboxes(
        _ outboxes: [Outbox],
        pairing: OutboxPairing,
        syncGrants: [JSONValue],
        knownGrants: [String: Set<String>],
        appUuidsByAppId: [String: String],
        now: Date,
        deviceKey: DeviceKey
    ) async {
        guard !outboxes.isEmpty else { return }
        let cache = self.releaseCache
        let api = self.apiClient
        let store = self.serverStore
        let coordinator = self.tokenCoordinator
        let customSender = self.outboxSender

        for box in outboxes {
            _ = try? await box.flush(
                pairing: pairing,
                generation: { appId in
                    (try? await cache.state(for: appId))?.currentGeneration
                },
                allowed: { appId, operation in
                    let grants: Set<String>
                    if let known = knownGrants[appId] {
                        grants = known
                    } else {
                        let cachedUuid = (try? await cache.state(for: appId))?.appUuid ?? ""
                        grants = Set(Self.parseGrants(
                            from: syncGrants,
                            appId: appId,
                            appUuid: cachedUuid,
                            deviceId: pairing.deviceId,
                            now: now
                        ))
                    }
                    return Outbox.isOperationAllowed(operation: operation, grants: grants)
                },
                send: { item in
                    let resolvedAppUuid: String?
                    if let knownUuid = appUuidsByAppId[item.appId], !knownUuid.isEmpty {
                        resolvedAppUuid = knownUuid
                    } else if let itemUuid = item.appUuid, !itemUuid.isEmpty {
                        resolvedAppUuid = itemUuid
                    } else {
                        resolvedAppUuid = (try? await cache.state(for: item.appId))?.appUuid
                    }

                    try await coordinator.executeWithRefresh(
                        apiClient: api,
                        serverStore: store,
                        key: deviceKey
                    ) { baseURL, accessToken in
                        if let customSender {
                            let effectiveItem: OutboxItem
                            if item.appUuid == nil, let resolvedAppUuid {
                                effectiveItem = OutboxItem(
                                    id: item.id,
                                    appId: item.appId,
                                    appUuid: resolvedAppUuid,
                                    serverId: item.serverId,
                                    deviceId: item.deviceId,
                                    targetGeneration: item.targetGeneration,
                                    operation: item.operation,
                                    payload: item.payload,
                                    idempotencyKey: item.idempotencyKey,
                                    target: item.target,
                                    createdAtMs: item.createdAtMs,
                                    attempts: item.attempts,
                                    nextAttemptAtMs: item.nextAttemptAtMs,
                                    status: item.status,
                                    lastError: item.lastError
                                )
                            } else {
                                effectiveItem = item
                            }
                            try await customSender(effectiveItem, baseURL, accessToken, deviceKey)
                        } else {
                            try await OutboxReplayHTTP.send(
                                item: item,
                                appUuid: resolvedAppUuid,
                                baseURL: baseURL,
                                accessToken: accessToken,
                                deviceKey: deviceKey,
                                apiClient: api
                            )
                        }
                    }
                }
            )
        }
    }

    private func sendAck(_ ack: DeviceAckRequest, deviceKey: DeviceKey) async throws {
        try await tokenCoordinator.executeWithRefresh(
            apiClient: apiClient,
            serverStore: serverStore,
            key: deviceKey
        ) { [apiClient, deviceKey] baseURL, accessToken in
            try await apiClient.ackDevice(
                baseURL: baseURL,
                key: deviceKey,
                accessToken: accessToken,
                ack: ack
            )
        }
    }

    private static func isPermanentActivationFailure(_ error: Error) -> Bool {
        if error is ReleaseVerificationError || error is ReleaseCacheError {
            return true
        }
        if let apiError = error as? APIClientError {
            switch apiError {
            case .objectHashMismatch, .responseTooLarge:
                return true
            case .httpError(let statusCode, _):
                return statusCode == 404 || statusCode == 410 || statusCode == 422
            case .invalidBaseURL, .insecureBaseURL, .untrustedServerCertificate,
                 .clockSkewTooLarge, .unauthenticated:
                return false
            }
        }
        return false
    }

    static func parseGrants(
        from grants: [JSONValue],
        appId: String,
        appUuid: String,
        deviceId: String? = nil,
        now: Date = Date()
    ) -> [String] {
        guard !grants.isEmpty else { return [] }
        var granted: Set<String> = []
        var denied: Set<String> = []

        for item in grants {
            guard let obj = item.objectValue else { continue }
            let targetAppId = obj["appId"]?.stringValue
            let targetAppUuid = obj["appUuid"]?.stringValue
            let matchesUuid = !appUuid.isEmpty && (
                targetAppId?.caseInsensitiveCompare(appUuid) == .orderedSame
                    || targetAppUuid?.caseInsensitiveCompare(appUuid) == .orderedSame
            )
            let matchesBundleId = !appId.isEmpty && targetAppId == appId
            guard matchesUuid || matchesBundleId else { continue }

            if let targetDeviceId = obj["deviceId"]?.stringValue, !targetDeviceId.isEmpty,
               let deviceId, !deviceId.isEmpty, targetDeviceId != deviceId {
                continue
            }

            if let revokedAt = obj["revokedAt"]?.stringValue, !revokedAt.isEmpty {
                continue
            }
            guard let cap = obj["capability"]?.stringValue ?? obj["grant"]?.stringValue, !cap.isEmpty else {
                continue
            }
            if let expVal = obj["expiresAt"], expVal != .null {
                guard let expStr = expVal.stringValue,
                      let expDate = parseRFC3339Date(expStr),
                      expDate > now else {
                    continue
                }
            }
            guard let decision = obj["decision"]?.stringValue else {
                continue
            }

            switch decision {
            case "allow":
                granted.insert(cap)
            case "deny", "denied", "revoked":
                denied.insert(cap)
            default:
                continue
            }
        }

        return Array(granted.subtracting(denied)).sorted()
    }

    private static func parseRFC3339Date(_ value: String) -> Date? {
        let withFrac = ISO8601DateFormatter()
        withFrac.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = withFrac.date(from: value) {
            return date
        }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        return plain.date(from: value)
    }
}
