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
    private let deviceKey: DeviceKey
    private let tokenCoordinator: TokenRefreshCoordinator
    private let profile: TreeProfile
    private let bootTimeout: Duration

    public init(
        apiClient: APIClient,
        serverStore: ServerStore,
        releaseCache: ReleaseCache,
        deviceKey: DeviceKey,
        tokenCoordinator: TokenRefreshCoordinator = TokenRefreshCoordinator(),
        profile: TreeProfile,
        bootTimeout: Duration = ReleaseCache.defaultBootTimeout
    ) {
        self.apiClient = apiClient
        self.serverStore = serverStore
        self.releaseCache = releaseCache
        self.deviceKey = deviceKey
        self.tokenCoordinator = tokenCoordinator
        self.profile = profile
        self.bootTimeout = bootTimeout
    }

    public func syncAll(
        instanceProvider: @MainActor @Sendable (String) -> AppInstance,
        activeAppId: @MainActor @Sendable () -> String?
    ) async throws -> SyncReport {
        let sync = try await tokenCoordinator.executeWithRefresh(
            apiClient: apiClient,
            serverStore: serverStore,
            key: deviceKey
        ) { [apiClient, deviceKey] baseURL, accessToken in
            try await apiClient.syncDevice(baseURL: baseURL, key: deviceKey, accessToken: accessToken)
        }

        guard let session = await serverStore.load() else {
            throw APIClientError.unauthenticated("Not paired with a server")
        }

        // Verify strictly against the trust root pinned during enrollment (A-03).
        let trustedKeys = try ReleaseVerifier.pinnedKeyMap(pinned: session.trustKeys)
        guard !trustedKeys.isEmpty else {
            throw ReleaseVerificationError.untrustedKey(keyId: "no-pinned-trust-root")
        }

        let targetName = profile == .watch ? "watchos" : "ios"
        let deviceId = session.deviceId ?? "local-device"
        var outcomes: [SyncAppOutcome] = []

        for app in sync.apps {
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
                    outcomes.append(SyncAppOutcome(
                        appId: app.appId,
                        appUuid: app.appUuid,
                        sequence: app.deployment.sequence,
                        status: .upToDate(generation: app.deployment.desiredGeneration)
                    ))
                    continue
                }
            }

            guard let release = app.release else {
                continue
            }

            var ackMachine = AckStateMachine(appUuid: app.appUuid, sequence: app.deployment.sequence)
            let observedBefore = existingState?.currentGeneration

            do {
                let downloadingAck = try ackMachine.transition(
                    to: .downloading,
                    observedGeneration: observedBefore,
                    detail: "Downloading generation \(app.deployment.desiredGeneration)"
                )
                try await sendAck(downloadingAck)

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
                try await sendAck(activatingAck)

                let granted = parseGrants(from: sync.grants, appId: app.appId, appUuid: app.appUuid)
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

                let instance = await instanceProvider(app.appId)
                let report = try await releaseCache.bootWithWatchdogReport(
                    appId: app.appId,
                    into: instance,
                    profile: profile,
                    deviceId: deviceId,
                    bootTimeout: bootTimeout
                )

                let currentlyActive = await activeAppId()
                if currentlyActive != nil && currentlyActive != app.appId {
                    await MainActor.run {
                        instance.sendLifecycle(.suspend)
                    }
                }

                switch report.outcome {
                case .healthy(let cached):
                    let healthyAck = try ackMachine.transition(
                        to: .healthy,
                        observedGeneration: cached.manifest.generation,
                        detail: "Healthy on generation \(cached.manifest.generation)"
                    )
                    try await sendAck(healthyAck)
                    outcomes.append(SyncAppOutcome(
                        appId: app.appId,
                        appUuid: app.appUuid,
                        sequence: app.deployment.sequence,
                        status: .activated(generation: cached.manifest.generation)
                    ))

                case .rolledBack(let failedGen, let reason, let fallback):
                    let failedAck = try ackMachine.transition(
                        to: .failed,
                        observedGeneration: failedGen,
                        detail: reason
                    )
                    try await sendAck(failedAck)
                    let rolledBackAck = try ackMachine.transition(
                        to: .rolledBack,
                        observedGeneration: fallback.manifest.generation,
                        detail: "Rolled back locally to generation \(fallback.manifest.generation): \(reason)"
                    )
                    try await sendAck(rolledBackAck)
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
                    let failedAck = try ackMachine.transition(
                        to: .failed,
                        observedGeneration: failedGen,
                        detail: reason
                    )
                    try await sendAck(failedAck)
                    outcomes.append(SyncAppOutcome(
                        appId: app.appId,
                        appUuid: app.appUuid,
                        sequence: app.deployment.sequence,
                        status: .failed(reason: reason)
                    ))

                case .none:
                    let failedAck = try ackMachine.transition(
                        to: .failed,
                        observedGeneration: nil,
                        detail: "No runnable release after activation"
                    )
                    try await sendAck(failedAck)
                    outcomes.append(SyncAppOutcome(
                        appId: app.appId,
                        appUuid: app.appUuid,
                        sequence: app.deployment.sequence,
                        status: .failed(reason: "No runnable release after activation")
                    ))
                }
            } catch {
                if let failedAck = try? ackMachine.transition(
                    to: .failed,
                    observedGeneration: observedBefore,
                    detail: error.localizedDescription
                ) {
                    try? await sendAck(failedAck)
                }
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .failed(reason: error.localizedDescription)
                ))
            }
        }

        return SyncReport(serverId: sync.serverId, serverTime: sync.serverTime, apps: outcomes)
    }

    private func sendAck(_ ack: DeviceAckRequest) async throws {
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

    private func parseGrants(from grants: [JSONValue], appId: String, appUuid: String) -> [String]? {
        guard !grants.isEmpty else { return nil }
        var matched: [String] = []
        for item in grants {
            guard let obj = item.objectValue else { continue }
            let targetAppId = obj["appId"]?.stringValue
            let targetAppUuid = obj["appUuid"]?.stringValue
            let matchesApp = (targetAppId == appId)
                || (targetAppUuid?.caseInsensitiveCompare(appUuid) == .orderedSame)
            if matchesApp {
                if let cap = obj["capability"]?.stringValue ?? obj["grant"]?.stringValue {
                    matched.append(cap)
                }
            }
        }
        return matched.isEmpty ? nil : matched
    }
}
