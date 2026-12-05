import CryptoKit
import Foundation
import os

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

/// One journaled conflict-retry window: the deployment it belongs to, when it was armed, and how
/// long it runs. Stamped in epoch seconds rather than `Date` so the file does not depend on
/// `JSONEncoder`'s date strategy. `SyncService` journals the ladder through `ReleaseCache`
/// (`ack-backoff.json`, next to that app's `pending-acks.json`); Android journals the same state as
/// `<stamped-at>\n<delay>` milliseconds per sequence in `ack-backoff-<sequence>`.
struct AckConflictBackoffEntry: Codable, Sendable, Equatable {
    var appUuid: String
    var sequence: Int
    /// Seconds since the unix epoch.
    var stampedAt: Double
    /// Seconds.
    var delay: Double
}

public actor SyncService {
    private static let logger = Logger(subsystem: "dev.smush", category: "SyncService")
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
    private var pendingAcksByAppId: [String: [DeviceAckRequest]] = [:]
    private var loadedPendingAckAppIds: Set<String> = []
    private var dirtyPendingAckAppIds: Set<String> = []
    private var busyAckAppIds: Set<String> = []
    private var ackWaitersByAppId: [String: [CheckedContinuation<Void, Never>]] = [:]
    private var pendingAckLoadTasksByAppId: [String: (id: UUID, task: Task<(acks: [DeviceAckRequest], discarded: Bool), Error>)] = [:]
    /// The bounded retry window armed by a CONFLICT that carried no usable
    /// `error.details.currentStatus` (ADR-0032), keyed by `(appId, appUuid, sequence)`. The map is
    /// the live copy of a journal written next to the app's pending-ack queue, so a relaunch keeps
    /// waiting out the window instead of resetting to an immediate retry (Android's
    /// `AckProgress.recordConflict` journals the same ladder).
    private var ackConflictBackoff: [AckBackoffKey: AckConflictBackoff] = [:]
    /// Apps whose journaled ladder has been read into `ackConflictBackoff` (lazily, like the queue).
    private var loadedAckBackoffAppIds: Set<String> = []
    /// Apps whose live ladder no longer matches its journal.
    private var dirtyAckBackoffAppIds: Set<String> = []

    static let maxAckDetailScalars = 512
    private static let maxPendingAckSequences = 64
    private static let maxPendingAckEntries = 64 * 8
    /// The bottom of the conflict retry ladder and its cap, matching Android's
    /// `AckProgress.FIRST_BACKOFF_DELAY_MS` / `MAX_BACKOFF_DELAY_MS` (1 s doubling to 1 h).
    private static let firstAckConflictBackoff: TimeInterval = 1
    private static let maxAckConflictBackoff: TimeInterval = 3_600

    /// One armed conflict-retry window: when it was stamped and how long it runs.
    private struct AckConflictBackoff {
        let stampedAt: Date
        let delay: TimeInterval
    }

    /// What an acknowledgement CONFLICT means, decided only from the status the client reported and
    /// the live status the server named in `error.details.currentStatus` (never the sync snapshot).
    ///
    /// This is RR39-009's AC-11 parity table, shared with Android's `ackConflictDisposition`
    /// (`clients/android/app/src/main/kotlin/com/smush/app/AckConflictDisposition.kt`) through
    /// `protocol/fixtures/ack-conflict-dispositions.json`, which both hosts run.
    enum AckConflictDisposition: Equatable {
        /// The client was still climbing the forward ladder and the server closed the row: the sequence
        /// is terminal, so the owed observation is dropped and the release is never installed.
        case terminal
        /// The row already reports this status or a later rung of the ladder (or an owed `failed` report
        /// was overtaken by `healthy` / `rolled_back`): the server has nothing left to learn, so the
        /// acknowledgement counts as satisfied and the install proceeds.
        case superseded
        /// A status this client knows that is neither terminal nor a later rung — today `blocked`, or a
        /// row that moved backwards. The transition is ambiguous, so the acknowledgement stays owed and
        /// is retried behind the conflict window: Android's `recordConflict` leg, parked and retried.
        case backoff
        /// No usable status at all: the server does not implement ADR-0032, so the transition is
        /// ambiguous and the acknowledgement is kept (fail closed) instead of discarded.
        case unsupportedServer
    }

    /// The B-04 forward ladder, in the order a healthy install walks it.
    nonisolated private static let ackForwardLadder: [DeviceAckStatus] =
        [.queued, .downloading, .activating, .healthy]

    /// The disposition table itself: a pure function of the reported status and the live status the
    /// server named (`nil` when the CONFLICT carried none). Ambiguous means parked, never installed:
    /// only a forward-ladder status the row has reached or passed satisfies the owed acknowledgement.
    nonisolated static func ackConflictDisposition(
        sent: DeviceAckStatus,
        currentStatus: String?
    ) -> AckConflictDisposition {
        guard let raw = currentStatus, let current = DeviceAckStatus(rawValue: raw) else {
            return .unsupportedServer
        }
        guard let sentIndex = ackForwardLadder.firstIndex(of: sent) else {
            if sent == .failed, current == .healthy || current == .rolledBack { return .superseded }
            return .backoff
        }
        if current == .failed || current == .rolledBack { return .terminal }
        if let currentIndex = ackForwardLadder.firstIndex(of: current), currentIndex >= sentIndex {
            return .superseded
        }
        return .backoff
    }

    /// The `error.details.currentStatus` a CONFLICT answer carried, or nil when it carried none.
    nonisolated static func ackConflictCurrentStatus(_ error: Error) -> String? {
        guard let apiError = error as? APIClientError,
              case .httpError(_, let problem) = apiError,
              case .string(let status)? = problem?.details?["currentStatus"] else {
            return nil
        }
        return status
    }

    /// The `error.details.currentStatus` a CONFLICT answer carried, kept only when it names a status
    /// this client knows: an unknown raw value is reported as nil, exactly like an absent field, so the
    /// caller's disposition becomes `unsupportedServer` (ADR-0032 and the ack-conflict disposition
    /// fixtures under `protocol/fixtures`) instead of surfacing a status it cannot interpret.
    nonisolated static func knownAckConflictStatus(_ error: Error) -> String? {
        guard let raw = ackConflictCurrentStatus(error), let known = DeviceAckStatus(rawValue: raw) else {
            return nil
        }
        return known.rawValue
    }

    /// A CONFLICT answer this client cannot conclude the sequence from: its
    /// `error.details.currentStatus` is missing, is not a deployment status this client knows, or names a
    /// known status that is neither terminal nor a later rung of the ladder (RR39-009). Either way the
    /// acknowledgement stays owed, the sequence is neither closed nor installed, and the sync surfaces
    /// this error rather than guessing that the ack had been superseded. ADR-0032 requires the field, so
    /// an answer without one is an unsupported server; `currentStatus` names the reported status when
    /// there was one to read.
    struct AckConflictUnsupportedServerError: Error, Sendable, Equatable, LocalizedError {
        let appId: String
        let sequence: Int
        /// The live status the server reported, when it reported one this client knows. Nil means the
        /// answer carried no usable status (an older server) or that the armed window was read back from
        /// the journal, which does not record what armed it.
        var currentStatus: String? = nil

        var reason: String {
            let cause: String
            if let currentStatus {
                cause = "the server reports the deployment row in \(currentStatus), a known status that "
                    + "neither closes the sequence nor supersedes this acknowledgement"
            } else {
                cause = "the server refused the acknowledgement without a usable "
                    + "error.details.currentStatus (ADR-0032)"
            }
            return "Unsupported server: \(cause) for deployment sequence \(sequence) of app \(appId); the "
                + "acknowledgement is retained and retried behind backoff, and the deployment is not installed"
        }

        var errorDescription: String? { reason }
    }

    struct AckSequenceKey: Hashable, Sendable {
        let appUuid: String
        let sequence: Int

        init(_ ack: DeviceAckRequest) {
            self.appUuid = ack.appUuid.lowercased()
            self.sequence = ack.sequence
        }

        init(appUuid: String, sequence: Int) {
            self.appUuid = appUuid.lowercased()
            self.sequence = sequence
        }
    }

    /// A journaled window's identity. `AckSequenceKey` is the queue-side key (an acknowledgement
    /// only carries its own uuid), while the journal is one file per app directory, so the key that
    /// addresses a window also names the app whose directory holds it.
    private struct AckBackoffKey: Hashable {
        let appId: String
        let appUuid: String
        let sequence: Int

        init(_ appId: String, _ key: AckSequenceKey) {
            self.appId = appId
            self.appUuid = key.appUuid
            self.sequence = key.sequence
        }
    }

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

    nonisolated public func makeServerCapabilityClient() -> DPoPServerCapabilityClient? {
        guard let deviceKey else { return nil }
        return DPoPServerCapabilityClient(
            apiClient: apiClient,
            serverStore: serverStore,
            tokenCoordinator: tokenCoordinator,
            deviceKey: deviceKey
        )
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
        var appUuidsByAppId: [String: String] = [:]

        await loadPendingAcksIfNeeded()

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
            try await releaseCache.setGrantPolicy(sync.grants, appId: app.appId, appUuid: app.appUuid, deviceId: deviceId, now: currentNow)
            let appInstance = await instanceProvider(app.appId)
            let grantedSet = Set(granted)
            let broker = await MainActor.run {
                appInstance.updateGrantedCapabilities(grantedSet)
                return appInstance.broker
            }
            seenBrokers[ObjectIdentifier(broker)] = broker
            await broker.setReleaseCache(releaseCache)
            await broker.setGrants(grantedSet, for: app.appId)
            await broker.setPairing(outboxPairing)
            await broker.setServerClient(makeServerCapabilityClient())

            // Retry any previously unsent terminal/healthy acks before short-circuiting on cached sequence state.
            let closedAcks: [DeviceAckRequest]
            do {
                closedAcks = try await flushPendingAcks(
                    forAppId: app.appId,
                    currentSequence: app.deployment.sequence,
                    deviceKey: deviceKey
                )
            } catch let conflict as AckConflictUnsupportedServerError {
                // An owed acknowledgement is stuck behind a server that gives no usable conflict
                // status: the sequence is neither closed nor installed this cycle and the report
                // names the condition (ADR-0032). Other apps continue.
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .failed(reason: conflict.reason)
                ))
                continue
            }

            // Reconcile durable observations even for terminal deployments, but do not install them.
            if closedAcks.contains(where: { $0.sequence == app.deployment.sequence && $0.appUuid.caseInsensitiveCompare(app.appUuid) == .orderedSame }) {
                continue
            }
            if app.deployment.status == "failed" || app.deployment.status == "rolled_back" {
                continue
            }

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
                if app.deployment.status != "activating" && app.deployment.status != "healthy" {
                    if try await sendAckBestEffort(downloadingAck, forAppId: app.appId, deviceKey: deviceKey) { continue }
                }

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
                if app.deployment.status != "healthy" {
                    if try await sendAckBestEffort(activatingAck, forAppId: app.appId, deviceKey: deviceKey) { continue }
                }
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
                if let conflict = error as? AckConflictUnsupportedServerError {
                    // The transition is ambiguous on an unsupported server: install nothing, journal
                    // nothing as accepted, and report no failure to the server for this sequence.
                    outcomes.append(SyncAppOutcome(
                        appId: app.appId,
                        appUuid: app.appUuid,
                        sequence: app.deployment.sequence,
                        status: .failed(reason: conflict.reason)
                    ))
                    continue
                }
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
                    var rollbackAcks: [DeviceAckRequest] = []
                    if let failedAck = try? ackMachine.transition(
                        to: .failed,
                        observedGeneration: app.deployment.desiredGeneration,
                        detail: Self.boundedAckDetail(reason)
                    ) {
                        rollbackAcks.append(failedAck)
                    }
                    if let rolledBackAck = try? ackMachine.transition(
                        to: .rolledBack,
                        observedGeneration: restored.manifest.generation,
                        detail: Self.boundedAckDetail(
                            "Rolled back locally to generation \(restored.manifest.generation): \(reason)"
                        )
                    ) {
                        rollbackAcks.append(rolledBackAck)
                    }
                    try await deliverOrQueueAcks(
                        rollbackAcks,
                        forAppId: app.appId,
                        deviceKey: deviceKey
                    )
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
                    detail: Self.boundedAckDetail(reason)
                ) {
                    try await deliverOrQueueAcks(
                        [failedAck],
                        forAppId: app.appId,
                        deviceKey: deviceKey
                    )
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
                    detail: Self.boundedAckDetail("Healthy on generation \(cached.manifest.generation)")
                ) {
                    try await deliverOrQueueAcks([healthyAck], forAppId: app.appId, deviceKey: deviceKey)
                }
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .activated(generation: cached.manifest.generation)
                ))

            case .rolledBack(let failedGen, let reason, let fallback):
                var rollbackAcks: [DeviceAckRequest] = []
                if let failedAck = try? ackMachine.transition(
                    to: .failed,
                    observedGeneration: failedGen,
                    detail: Self.boundedAckDetail(reason)
                ) {
                    rollbackAcks.append(failedAck)
                }
                if let rolledBackAck = try? ackMachine.transition(
                    to: .rolledBack,
                    observedGeneration: fallback.manifest.generation,
                    detail: Self.boundedAckDetail(
                        "Rolled back locally to generation \(fallback.manifest.generation): \(reason)"
                    )
                ) {
                    rollbackAcks.append(rolledBackAck)
                }
                try await deliverOrQueueAcks(rollbackAcks, forAppId: app.appId, deviceKey: deviceKey)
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
                    detail: Self.boundedAckDetail(reason)
                ) {
                    try await deliverOrQueueAcks([failedAck], forAppId: app.appId, deviceKey: deviceKey)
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
                    try await deliverOrQueueAcks([failedAck], forAppId: app.appId, deviceKey: deviceKey)
                }
                outcomes.append(SyncAppOutcome(
                    appId: app.appId,
                    appUuid: app.appUuid,
                    sequence: app.deployment.sequence,
                    status: .failed(reason: "No runnable release after activation")
                ))
            }
        }

        let cachedAppIds = await releaseCache.listCachedApps()
        let pendingCandidateIds = Set(pendingAcksByAppId.keys).union(dirtyPendingAckAppIds).union(
            cachedAppIds.filter { !loadedPendingAckAppIds.contains($0) }
        )
        for pendingAppId in pendingCandidateIds.sorted() where !syncedAppIds.contains(pendingAppId) {
            try await flushPendingAcks(forAppId: pendingAppId, currentSequence: nil, deviceKey: deviceKey)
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
            try? await releaseCache.setGrantPolicy(sync.grants, appId: cachedAppId, appUuid: cachedUuid, deviceId: deviceId, now: currentNow)
            let appInstance = await instanceProvider(cachedAppId)
            let grantedSet = Set(granted)
            let broker = await MainActor.run {
                appInstance.updateGrantedCapabilities(grantedSet)
                return appInstance.broker
            }
            seenBrokers[ObjectIdentifier(broker)] = broker
            await broker.setReleaseCache(releaseCache)
            await broker.setGrants(grantedSet, for: cachedAppId)
            await broker.setPairing(outboxPairing)
            await broker.setServerClient(makeServerCapabilityClient())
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
            appUuidsByAppId: appUuidsByAppId,
            deviceKey: deviceKey
        )

        return SyncReport(serverId: sync.serverId, serverTime: sync.serverTime, apps: outcomes)
    }

    private func flushOutboxes(
        _ outboxes: [Outbox],
        pairing: OutboxPairing,
        syncGrants: [JSONValue],
        appUuidsByAppId: [String: String],
        deviceKey: DeviceKey
    ) async {
        guard !outboxes.isEmpty else { return }
        let cache = self.releaseCache
        let api = self.apiClient
        let store = self.serverStore
        let coordinator = self.tokenCoordinator
        let customSender = self.outboxSender
        let clock = self.nowProvider

        for box in outboxes {
            _ = try? await box.flush(
                pairing: pairing,
                generation: { appId in
                    (try? await cache.state(for: appId))?.currentGeneration
                },
                allowed: { appId, operation in
                    let cachedState = try? await cache.state(for: appId)
                    let cachedUuid = appUuidsByAppId[appId] ?? cachedState?.appUuid ?? ""
                    let grants = Set(Self.parseGrants(
                        from: syncGrants, appId: appId, appUuid: cachedUuid,
                        deviceId: pairing.deviceId, now: clock()
                    ))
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

    static func boundedAckDetail(_ detail: String) -> String {
        let scalars = detail.unicodeScalars
        guard scalars.count > maxAckDetailScalars else { return detail }
        return String(scalars.prefix(maxAckDetailScalars))
    }

    private static func boundedAck(_ ack: DeviceAckRequest) -> DeviceAckRequest {
        guard let detail = ack.detail else { return ack }
        let clamped = boundedAckDetail(detail)
        guard clamped != detail else { return ack }
        return DeviceAckRequest(
            appUuid: ack.appUuid,
            sequence: ack.sequence,
            status: ack.status,
            observedGeneration: ack.observedGeneration,
            detail: clamped
        )
    }

    private static func isNonRetryableAckError(_ error: Error) -> Bool {
        if let apiError = error as? APIClientError,
           case .httpError(let statusCode, let problem) = apiError {
            if problem?.code == .STALE_REVISION {
                return true
            }
            if (400..<500).contains(statusCode) && statusCode != 401 && statusCode != 408 && statusCode != 429 {
                return true
            }
        }
        return false
    }

    private static func isStaleOrMissingAckError(_ error: Error) -> Bool {
        if let apiError = error as? APIClientError,
           case .httpError(let statusCode, let problem) = apiError {
            return problem?.code == .STALE_REVISION || statusCode == 404
        }
        return false
    }

    private static func isConflictAckError(_ error: Error) -> Bool {
        if let apiError = error as? APIClientError,
           case .httpError(let statusCode, let problem) = apiError {
            return statusCode == 409 && problem?.code == .CONFLICT
        }
        return false
    }

    /// The disposition of a CONFLICT answer, read through the pure table above. The reported status is
    /// the ack's own status, so a `blocked` row and a backwards row are ambiguous rather than superseded
    /// (RR39-009), and only a missing or unknown status calls the server unsupported.
    private static func ackConflictDisposition(
        _ error: Error,
        sent: DeviceAckStatus,
        appId: String
    ) -> AckConflictDisposition {
        let disposition = ackConflictDisposition(
            sent: sent,
            currentStatus: ackConflictCurrentStatus(error)
        )
        if disposition == .unsupportedServer {
            logger.warning("Server is unsupported: acknowledgement conflict lacks usable currentStatus (ADR-0032), app \(appId, privacy: .private)")
        }
        return disposition
    }

    /// The armed window for `key` while it is still usable. A window stamped in the future (the
    /// wall clock moved backwards through it) or holding a delay outside the ladder can only be
    /// corruption: it is dropped, which shortens the wait to one window rather than removing it —
    /// the same degradation Android's `readBackoff` chooses (RR34-004). A drop also dirties the
    /// journal, so the unusable entry is not read again on the next launch.
    private func usableAckConflictBackoff(_ key: AckBackoffKey, now: Date) -> AckConflictBackoff? {
        guard let window = ackConflictBackoff[key] else { return nil }
        guard window.stampedAt <= now,
              window.delay >= Self.firstAckConflictBackoff,
              window.delay <= Self.maxAckConflictBackoff else {
            ackConflictBackoff[key] = nil
            dirtyAckBackoffAppIds.insert(key.appId)
            return nil
        }
        return window
    }

    /// True while a conflicted acknowledgement must not be re-sent (Android's `backoffActive`).
    /// Reads the journal on first use per app, so a relaunch is held by the window its predecessor
    /// armed.
    func ackConflictBackoffActive(appId: String, for key: AckSequenceKey, now: Date) async -> Bool {
        await loadAckConflictBackoffIfNeeded(appId: appId)
        let window = usableAckConflictBackoff(AckBackoffKey(appId, key), now: now)
        await flushAckBackoffJournal(appId: appId)
        guard let window else { return false }
        return window.delay > now.timeIntervalSince(window.stampedAt)
    }

    /// Arm or advance the retry window (Android's `recordConflict`): 1 s, then doubling to the cap.
    /// A journal write failure is logged, never thrown: the live window still holds this cycle and
    /// the acknowledgement it guards is durable on its own.
    func recordAckConflictBackoff(appId: String, for key: AckSequenceKey, now: Date) async {
        await loadAckConflictBackoffIfNeeded(appId: appId)
        let backoffKey = AckBackoffKey(appId, key)
        let previous = usableAckConflictBackoff(backoffKey, now: now)?.delay ?? 0
        let delay = previous < Self.firstAckConflictBackoff
            ? Self.firstAckConflictBackoff
            : min(previous * 2, Self.maxAckConflictBackoff)
        ackConflictBackoff[backoffKey] = AckConflictBackoff(stampedAt: now, delay: delay)
        dirtyAckBackoffAppIds.insert(appId)
        await flushAckBackoffJournal(appId: appId)
    }

    /// Forget a window: the server accepted the acknowledgement, closed the sequence as terminal,
    /// or reported the row stale — the three places Android deletes `ack-backoff-<sequence>`.
    func clearAckConflictBackoff(appId: String, for key: AckSequenceKey) async {
        await loadAckConflictBackoffIfNeeded(appId: appId)
        guard ackConflictBackoff.removeValue(forKey: AckBackoffKey(appId, key)) != nil else { return }
        dirtyAckBackoffAppIds.insert(appId)
        await flushAckBackoffJournal(appId: appId)
    }

    /// Drop every window of `appId` whose sequence is no longer owed. `sequences` is the queue that
    /// survived `normalizedPendingAcks`, so a sequence evicted by its caps loses its window too —
    /// the per-app form of Android's `sweep()` of superseded `ack-backoff-<n>` (RR32-004: a
    /// recycled sequence number must never inherit a stale window).
    private func pruneAckConflictBackoff(appId: String, keeping sequences: Set<Int>) async {
        await loadAckConflictBackoffIfNeeded(appId: appId)
        guard loadedAckBackoffAppIds.contains(appId) else { return }
        var changed = false
        for key in Array(ackConflictBackoff.keys) where key.appId == appId && !sequences.contains(key.sequence) {
            ackConflictBackoff.removeValue(forKey: key)
            changed = true
        }
        if changed {
            dirtyAckBackoffAppIds.insert(appId)
        }
        await flushAckBackoffJournal(appId: appId)
    }

    /// Read `appId`'s journal once into the live map, dropping unusable entries. An unreadable
    /// journal is Android's `readBackoff` returning null: no window, so the next conflict re-arms at
    /// the 1 s bottom of the ladder instead of the sync failing over a backoff file.
    private func loadAckConflictBackoffIfNeeded(appId: String) async {
        guard !loadedAckBackoffAppIds.contains(appId) else { return }
        loadedAckBackoffAppIds.insert(appId)
        let entries: [AckConflictBackoffEntry]
        do {
            entries = try await releaseCache.ackConflictBackoff(for: appId)
        } catch {
            Self.logger.error(
                "Conflict-backoff journal read failed for \(appId, privacy: .private): \(String(describing: error), privacy: .private)"
            )
            return
        }
        let now = nowProvider()
        var dropped = 0
        for entry in entries {
            guard let window = Self.ackConflictWindow(from: entry, now: now) else {
                dropped += 1
                continue
            }
            let key = AckSequenceKey(appUuid: entry.appUuid, sequence: entry.sequence)
            ackConflictBackoff[AckBackoffKey(appId, key)] = window
        }
        if dropped > 0 || entries.count > Self.maxPendingAckSequences {
            Self.logger.warning("Discarded \(dropped) unusable conflict-backoff entries for \(appId, privacy: .private)")
            dirtyAckBackoffAppIds.insert(appId)
            await flushAckBackoffJournal(appId: appId)
        }
    }

    /// Write `appId`'s live ladder back to its journal, bounded to `maxPendingAckSequences`
    /// sequences — the cap `normalizedPendingAcks` puts on the queue the windows guard — by dropping
    /// the oldest sequences first. The whole ladder lives in one file, so an empty ladder deletes it.
    private func flushAckBackoffJournal(appId: String) async {
        guard dirtyAckBackoffAppIds.contains(appId), loadedAckBackoffAppIds.contains(appId) else { return }
        dirtyAckBackoffAppIds.remove(appId)
        var windows: [AckBackoffKey: AckConflictBackoff] = [:]
        for (key, window) in ackConflictBackoff where key.appId == appId {
            windows[key] = window
        }
        let sequences = Set(windows.keys.map(\.sequence)).sorted()
        let dropped = Set(sequences.prefix(max(sequences.count - Self.maxPendingAckSequences, 0)))
        if !dropped.isEmpty {
            Self.logger.warning("Dropped \(dropped.count) conflict-backoff windows beyond the sequence cap")
        }
        for key in Array(windows.keys) where dropped.contains(key.sequence) {
            ackConflictBackoff.removeValue(forKey: key)
        }
        let entries = windows.keys
            .filter { !dropped.contains($0.sequence) }
            .sorted { $0.sequence < $1.sequence }
            .compactMap { key -> AckConflictBackoffEntry? in
                guard let window = windows[key] else { return nil }
                return AckConflictBackoffEntry(
                    appUuid: key.appUuid,
                    sequence: key.sequence,
                    stampedAt: window.stampedAt.timeIntervalSince1970,
                    delay: window.delay
                )
            }
        do {
            try await releaseCache.setAckConflictBackoff(entries, for: appId)
        } catch {
            // Only the window's durability is lost; the live ladder still holds this cycle.
            Self.logger.error(
                "Conflict-backoff journal write failed for \(appId, privacy: .private): \(String(describing: error), privacy: .private)"
            )
            dirtyAckBackoffAppIds.insert(appId)
        }
    }

    /// A journalled entry as a window, or nil when it cannot be one: an empty uuid, a negative
    /// sequence, a stamp before the epoch, a stamp the current clock has not reached (the host clock
    /// moved backwards through it), or a delay outside the ladder. The same refusals
    /// `usableAckConflictBackoff` makes in memory, and Android's `readBackoff` deletes rather than
    /// believes them (RR32-005, RR34-004): a discard costs one window, never a sequence parked for
    /// centuries.
    private static func ackConflictWindow(from entry: AckConflictBackoffEntry, now: Date) -> AckConflictBackoff? {
        guard !entry.appUuid.isEmpty, entry.sequence >= 0,
              entry.stampedAt.isFinite, entry.stampedAt >= 0,
              entry.delay.isFinite,
              entry.delay >= firstAckConflictBackoff,
              entry.delay <= maxAckConflictBackoff else {
            return nil
        }
        let stampedAt = Date(timeIntervalSince1970: entry.stampedAt)
        guard stampedAt <= now else { return nil }
        return AckConflictBackoff(stampedAt: stampedAt, delay: entry.delay)
    }

    private static func enqueueAck(_ ack: DeviceAckRequest, into queue: inout [DeviceAckRequest]) {
        let bounded = boundedAck(ack)
        let key = AckSequenceKey(bounded)
        if let existingIndex = queue.firstIndex(where: { AckSequenceKey($0) == key && $0.status == bounded.status }) {
            let generation = bounded.observedGeneration ?? queue[existingIndex].observedGeneration
            queue = queue.enumerated().filter { item in
                item.offset <= existingIndex || AckSequenceKey(item.element) != key
            }.map { $0.element }
            queue[existingIndex] = DeviceAckRequest(
                appUuid: bounded.appUuid, sequence: bounded.sequence, status: bounded.status,
                observedGeneration: generation, detail: bounded.detail
            )
        } else {
            queue.append(bounded)
        }
    }

    private static func normalizedPendingAcks(_ acks: [DeviceAckRequest]) -> [DeviceAckRequest] {
        var result: [DeviceAckRequest] = []
        for ack in acks {
            enqueueAck(ack, into: &result)
        }
        let sequences = Set(result.map(\.sequence)).sorted()
        if sequences.count > maxPendingAckSequences {
            let dropped = Set(sequences.prefix(sequences.count - maxPendingAckSequences))
            result.removeAll { dropped.contains($0.sequence) }
            logger.warning("Dropped \(dropped.count) superseded acknowledgement sequences from queue")
        }
        while result.count > maxPendingAckEntries, let oldest = result.map(\.sequence).min() {
            result.removeAll { $0.sequence == oldest }
            logger.warning("Dropped acknowledgement sequence to enforce entry limit")
        }
        return result
    }

    private func setInMemoryPendingAcks(_ acks: [DeviceAckRequest], forAppId appId: String) {
        if acks.isEmpty {
            pendingAcksByAppId.removeValue(forKey: appId)
        } else {
            pendingAcksByAppId[appId] = acks
        }
    }

    private func mergeLoadedPendingAcks(_ acks: [DeviceAckRequest], forAppId appId: String) {
        guard !loadedPendingAckAppIds.contains(appId) else { return }
        let normalized = Self.normalizedPendingAcks(acks)
        if !normalized.isEmpty {
            if let existing = pendingAcksByAppId[appId], !existing.isEmpty {
                var merged = normalized
                for ack in existing {
                    Self.enqueueAck(ack, into: &merged)
                }
                setInMemoryPendingAcks(Self.normalizedPendingAcks(merged), forAppId: appId)
            } else {
                pendingAcksByAppId[appId] = normalized
            }
        }
        loadedPendingAckAppIds.insert(appId)
        if (pendingAcksByAppId[appId] ?? []) != acks {
            dirtyPendingAckAppIds.insert(appId)
        }
    }

    private func readPendingAcksFromDisk(forAppId appId: String) async throws -> [DeviceAckRequest] {
        let entry: (id: UUID, task: Task<(acks: [DeviceAckRequest], discarded: Bool), Error>)
        if let existing = pendingAckLoadTasksByAppId[appId] {
            entry = existing
        } else {
            let cache = self.releaseCache
            let created = Task<(acks: [DeviceAckRequest], discarded: Bool), Error> {
                try await cache.pendingAcksForSync(for: appId)
            }
            entry = (UUID(), created)
            pendingAckLoadTasksByAppId[appId] = entry
        }
        do {
            let acks = try await entry.task.value
            if pendingAckLoadTasksByAppId[appId]?.id == entry.id {
                pendingAckLoadTasksByAppId.removeValue(forKey: appId)
            }
            if acks.discarded {
                Self.logger.warning("Discarding oversized pending acknowledgement queue")
                dirtyPendingAckAppIds.insert(appId)
            }
            return acks.acks
        } catch {
            if pendingAckLoadTasksByAppId[appId]?.id == entry.id {
                pendingAckLoadTasksByAppId.removeValue(forKey: appId)
            }
            throw error
        }
    }

    private func loadPendingAcksIfNeeded() async {
        let cachedAppIds = await releaseCache.listCachedApps()
        for appId in cachedAppIds {
            await loadPendingAcksIfNeeded(forAppId: appId)
        }
    }

    private func loadPendingAcksIfNeeded(forAppId appId: String) async {
        if loadedPendingAckAppIds.contains(appId) {
            return
        }
        do {
            let acks = try await readPendingAcksFromDisk(forAppId: appId)
            mergeLoadedPendingAcks(acks, forAppId: appId)
        } catch {
            Self.logger.error("Pending acknowledgement queue read failed for \(appId, privacy: .private): \(String(describing: error), privacy: .private)")
        }
    }

    private func updatePendingAcks(_ acks: [DeviceAckRequest], forAppId appId: String) async throws {
        let normalized = Self.normalizedPendingAcks(acks)
        if loadedPendingAckAppIds.contains(appId) {
            setInMemoryPendingAcks(normalized, forAppId: appId)
            dirtyPendingAckAppIds.insert(appId)
            try await persistPendingAcks(forAppId: appId)
            return
        }

        // The on-disk queue has not been loaded yet (e.g. an earlier read failed with EIO).
        // Merge with disk first so an unread persisted queue is never overwritten.
        do {
            let diskAcks = try await readPendingAcksFromDisk(forAppId: appId)
            let finalQueue: [DeviceAckRequest]
            if loadedPendingAckAppIds.contains(appId) {
                var merged = pendingAcksByAppId[appId] ?? []
                for ack in normalized {
                    Self.enqueueAck(ack, into: &merged)
                }
                finalQueue = Self.normalizedPendingAcks(merged)
            } else {
                var merged = Self.normalizedPendingAcks(diskAcks)
                for ack in normalized {
                    Self.enqueueAck(ack, into: &merged)
                }
                finalQueue = Self.normalizedPendingAcks(merged)
                loadedPendingAckAppIds.insert(appId)
            }
            setInMemoryPendingAcks(finalQueue, forAppId: appId)
        } catch {
            // Disk is still unreadable; keep in-memory updates without overwriting disk.
            setInMemoryPendingAcks(normalized, forAppId: appId)
            dirtyPendingAckAppIds.insert(appId)
            throw error
        }
        dirtyPendingAckAppIds.insert(appId)
        try await persistPendingAcks(forAppId: appId)
    }

    private func persistPendingAcks(forAppId appId: String) async throws {
        guard dirtyPendingAckAppIds.contains(appId), loadedPendingAckAppIds.contains(appId) else { return }
        let snapshot = pendingAcksByAppId[appId] ?? []
        try await releaseCache.setPendingAcks(snapshot, for: appId)
        if (pendingAcksByAppId[appId] ?? []) == snapshot {
            dirtyPendingAckAppIds.remove(appId)
        }
    }

    func pendingAcks(forAppId appId: String) async -> [DeviceAckRequest] {
        await loadPendingAcksIfNeeded(forAppId: appId)
        return pendingAcksByAppId[appId] ?? []
    }

    func ackWaiterCount(forAppId appId: String) -> Int {
        ackWaitersByAppId[appId]?.count ?? 0
    }

    private func acquireAckQueue(forAppId appId: String) async {
        if busyAckAppIds.insert(appId).inserted { return }
        await withCheckedContinuation { continuation in
            ackWaitersByAppId[appId, default: []].append(continuation)
        }
    }

    private func releaseAckQueue(forAppId appId: String) {
        if var waiters = ackWaitersByAppId[appId], !waiters.isEmpty {
            let next = waiters.removeFirst()
            ackWaitersByAppId[appId] = waiters.isEmpty ? nil : waiters
            next.resume()
        } else {
            busyAckAppIds.remove(appId)
        }
    }

    /// Throws when undelivered acknowledgements could not be made durable. Some earlier
    /// acknowledgements in the batch may already have been delivered when this happens.
    @discardableResult
    func deliverOrQueueAcks(
        _ acks: [DeviceAckRequest],
        forAppId appId: String,
        deviceKey: DeviceKey
    ) async throws -> [DeviceAckRequest] {
        await acquireAckQueue(forAppId: appId)
        defer { releaseAckQueue(forAppId: appId) }
        var previous = pendingAcksByAppId[appId] ?? []
        var staged = previous
        for ack in acks { Self.enqueueAck(ack, into: &staged) }
        if !acks.isEmpty {
            setInMemoryPendingAcks(Self.normalizedPendingAcks(staged), forAppId: appId)
            dirtyPendingAckAppIds.insert(appId)
        }
        if !loadedPendingAckAppIds.contains(appId) {
            do {
                let disk = try await readPendingAcksFromDisk(forAppId: appId)
                previous = Self.normalizedPendingAcks(disk + previous)
                var merged = previous
                for ack in acks { Self.enqueueAck(ack, into: &merged) }
                setInMemoryPendingAcks(Self.normalizedPendingAcks(merged), forAppId: appId)
                loadedPendingAckAppIds.insert(appId)
                if previous != disk || !acks.isEmpty { dirtyPendingAckAppIds.insert(appId) }
            } catch {
                dirtyPendingAckAppIds.insert(appId)
                Self.logger.error("Pending acknowledgement queue read failed for \(appId, privacy: .private): \(String(describing: error), privacy: .private)")
            }
        }
        if acks.isEmpty {
            try await persistPendingAcks(forAppId: appId)
            return []
        }
        if !loadedPendingAckAppIds.contains(appId) {
            var deferred = pendingAcksByAppId[appId] ?? []
            for ack in acks { Self.enqueueAck(ack, into: &deferred) }
            try await updatePendingAcks(deferred, forAppId: appId)
            return []
        }
        // Make the staged batch durable before direct delivery when possible. A failed
        // write leaves it dirty in memory; delivery can still succeed.
        do {
            try await persistPendingAcks(forAppId: appId)
        } catch {
            Self.logger.error("Pending acknowledgement write-ahead failed: \(String(describing: error), privacy: .private)")
        }
        var remaining = previous
        var sendBlocked = !remaining.isEmpty
        var droppedStaleSequences: Set<AckSequenceKey> = []
        var closedAcks: [DeviceAckRequest] = []
        var unsupportedAckServer: AckConflictUnsupportedServerError?

        for ack in acks {
            let bounded = Self.boundedAck(ack)
            let seqKey = AckSequenceKey(bounded)
            if droppedStaleSequences.contains(seqKey) {
                continue
            }
            if await ackConflictBackoffActive(appId: appId, for: seqKey, now: nowProvider()) {
                // Inside the conflict retry window: the observation stays queued, nothing is sent
                // for it, and this cycle does not install the sequence (Android's `backoffActive`
                // leg, which skips the deployment). The sequence is neither closed nor reported
                // failed; the caller is told the transition is unresolved. The journaled window holds
                // only the stamp and the delay, so this path cannot say which ambiguous conflict — an
                // unusable status (ADR-0032) or an unconvincing known one (RR39-009) — armed it.
                Self.enqueueAck(bounded, into: &remaining)
                sendBlocked = true
                unsupportedAckServer = AckConflictUnsupportedServerError(appId: appId, sequence: bounded.sequence)
                continue
            }
            if sendBlocked {
                Self.enqueueAck(bounded, into: &remaining)
                continue
            }
            do {
                try await sendAck(bounded, deviceKey: deviceKey)
                await clearAckConflictBackoff(appId: appId, for: seqKey)
                if bounded.status == .failed || bounded.status == .rolledBack { closedAcks.append(bounded) }
            } catch {
                if Self.isStaleOrMissingAckError(error) {
                    droppedStaleSequences.insert(seqKey)
                    await clearAckConflictBackoff(appId: appId, for: seqKey)
                    remaining.removeAll { AckSequenceKey($0) == seqKey }
                    continue
                }
                if Self.isConflictAckError(error) {
                    let liveStatus = Self.knownAckConflictStatus(error)
                    switch Self.ackConflictDisposition(error, sent: bounded.status, appId: appId) {
                    case .terminal:
                        await clearAckConflictBackoff(appId: appId, for: seqKey)
                        closedAcks.append(bounded)
                    case .superseded:
                        break
                    case .backoff, .unsupportedServer:
                        // Fail closed (ADR-0032 / RR39-009): the ack stays owed, the retry ladder advances,
                        // the queue is blocked behind it, and the caller learns the transition was
                        // ambiguous instead of installing against it — the disposition Android's BACKOFF
                        // leg takes (park the sequence, retry behind the window).
                        Self.enqueueAck(bounded, into: &remaining)
                        sendBlocked = true
                        await recordAckConflictBackoff(appId: appId, for: seqKey, now: nowProvider())
                        unsupportedAckServer = AckConflictUnsupportedServerError(
                            appId: appId, sequence: bounded.sequence, currentStatus: liveStatus
                        )
                    }
                    continue
                }
                // Queue every transient failure so later transitions can be delivered in order.
                if !Self.isNonRetryableAckError(error) {
                    Self.enqueueAck(bounded, into: &remaining)
                    sendBlocked = true
                }
            }
        }

        let retainedAcks = Self.normalizedPendingAcks(remaining)
        setInMemoryPendingAcks(retainedAcks, forAppId: appId)
        await pruneAckConflictBackoff(appId: appId, keeping: Set(retainedAcks.map(\.sequence)))
        if !acks.isEmpty || remaining != previous || dirtyPendingAckAppIds.contains(appId) {
            do {
                try await updatePendingAcks(remaining, forAppId: appId)
            } catch {
                if !remaining.isEmpty { throw error }
                Self.logger.error("Pending acknowledgement cleanup failed: \(String(describing: error), privacy: .private)")
            }
        }
        // Surface the unsupported-server condition only after the retained queue is durable.
        if let conflict = unsupportedAckServer { throw conflict }
        return closedAcks
    }

    @discardableResult
    func flushPendingAcks(
        forAppId appId: String,
        currentSequence: Int?,
        deviceKey: DeviceKey
    ) async throws -> [DeviceAckRequest] {
        await acquireAckQueue(forAppId: appId)
        defer { releaseAckQueue(forAppId: appId) }
        await loadPendingAcksIfNeeded(forAppId: appId)
        guard loadedPendingAckAppIds.contains(appId) else { return [] }
        do {
            try await persistPendingAcks(forAppId: appId)
        } catch {
            if !(pendingAcksByAppId[appId] ?? []).isEmpty { throw error }
            Self.logger.error("Pending acknowledgement cleanup failed: \(String(describing: error), privacy: .private)")
            return []
        }
        guard let previous = pendingAcksByAppId[appId], !previous.isEmpty else {
            // Nothing is owed, so no window may be owed either: a journal left by an acknowledgement
            // that has since been delivered, closed or evicted is dead state (Android's `sweep()`).
            await pruneAckConflictBackoff(appId: appId, keeping: [])
            return []
        }
        // Older persisted observations must be attempted before newer deployments.
        let queue = previous
        guard !queue.isEmpty else {
            try await updatePendingAcks([], forAppId: appId)
            return []
        }
        var remaining: [DeviceAckRequest] = []
        var sendBlocked = false
        var droppedStaleSequences: Set<AckSequenceKey> = []
        var closedAcks: [DeviceAckRequest] = []
        var unsupportedAckServer: AckConflictUnsupportedServerError?

        for ack in queue {
            let bounded = Self.boundedAck(ack)
            let seqKey = AckSequenceKey(bounded)
            if droppedStaleSequences.contains(seqKey) {
                continue
            }
            if await ackConflictBackoffActive(appId: appId, for: seqKey, now: nowProvider()) {
                // Inside the conflict retry window: keep the observation, send nothing for it, and
                // skip the deployment this cycle (Android's `backoffActive` leg). No terminal mark,
                // no failure reported to the server; the caller is told the server is unsupported.
                Self.enqueueAck(bounded, into: &remaining)
                sendBlocked = true
                unsupportedAckServer = AckConflictUnsupportedServerError(appId: appId, sequence: bounded.sequence)
                continue
            }
            if sendBlocked {
                Self.enqueueAck(bounded, into: &remaining)
                continue
            }
            do {
                try await sendAck(bounded, deviceKey: deviceKey)
                await clearAckConflictBackoff(appId: appId, for: seqKey)
                if bounded.status == .failed || bounded.status == .rolledBack { closedAcks.append(bounded) }
            } catch {
                if Self.isStaleOrMissingAckError(error) {
                    droppedStaleSequences.insert(seqKey)
                    await clearAckConflictBackoff(appId: appId, for: seqKey)
                    remaining.removeAll { AckSequenceKey($0) == seqKey }
                    continue
                }
                if Self.isConflictAckError(error) {
                    let liveStatus = Self.knownAckConflictStatus(error)
                    switch Self.ackConflictDisposition(error, sent: bounded.status, appId: appId) {
                    case .terminal:
                        await clearAckConflictBackoff(appId: appId, for: seqKey)
                        closedAcks.append(bounded)
                    case .superseded:
                        break
                    case .backoff, .unsupportedServer:
                        // Fail closed (ADR-0032 / RR39-009): keep the owed observation, advance the retry
                        // ladder, block the queue behind it, and surface the ambiguous transition instead
                        // of installing against it — the disposition Android's BACKOFF leg takes.
                        Self.enqueueAck(bounded, into: &remaining)
                        sendBlocked = true
                        await recordAckConflictBackoff(appId: appId, for: seqKey, now: nowProvider())
                        unsupportedAckServer = AckConflictUnsupportedServerError(
                            appId: appId, sequence: bounded.sequence, currentStatus: liveStatus
                        )
                    }
                    continue
                }
                if Self.isNonRetryableAckError(error) {
                    continue
                }
                Self.enqueueAck(bounded, into: &remaining)
                sendBlocked = true
            }
        }

        await pruneAckConflictBackoff(appId: appId, keeping: Set(remaining.map(\.sequence)))
        if remaining != previous {
            do {
                try await updatePendingAcks(remaining, forAppId: appId)
            } catch {
                Self.logger.error("Pending acknowledgement cleanup failed: \(String(describing: error), privacy: .private)")
            }
        }
        // Surface the unsupported-server condition only after the retained queue is durable.
        if let conflict = unsupportedAckServer { throw conflict }
        return closedAcks
    }

    private func sendAckBestEffort(_ ack: DeviceAckRequest, forAppId appId: String, deviceKey: DeviceKey) async throws -> Bool {
        do {
            let closed = try await deliverOrQueueAcks([ack], forAppId: appId, deviceKey: deviceKey)
            return !closed.isEmpty
        } catch is CancellationError {
            throw CancellationError()
        } catch let conflict as AckConflictUnsupportedServerError {
            // Not best-effort: an ambiguous conflict on an unsupported server must stop this
            // install rather than be swallowed while the candidate is activated.
            throw conflict
        } catch {
            // A disk error must not abort activation; the in-memory queue is retained for retry.
            return false
        }
    }

    private func sendAck(_ ack: DeviceAckRequest, deviceKey: DeviceKey) async throws {
        let bounded = Self.boundedAck(ack)
        try await tokenCoordinator.executeWithRefresh(
            apiClient: apiClient,
            serverStore: serverStore,
            key: deviceKey
        ) { [apiClient, deviceKey] baseURL, accessToken in
            try await apiClient.ackDevice(
                baseURL: baseURL,
                key: deviceKey,
                accessToken: accessToken,
                ack: bounded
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
               targetDeviceId != deviceId {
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
