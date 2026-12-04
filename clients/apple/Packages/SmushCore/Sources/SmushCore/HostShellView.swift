import Combine
import CryptoKit
import Foundation
import SwiftUI
#if canImport(AVFoundation)
import AVFoundation
#endif

public struct LaunchOptions: Sendable, Equatable {
    public let safeMode: Bool
    public let demoName: String?

    /// TEST-ONLY: logical names of signed fixture releases to install at launch (`-SmushFixtureApps a,b`).
    /// Empty unless a UI test passes the flag; see `SmushHostController.seedFixtureAppsForTesting`.
    public let fixtureApps: [String]

    /// TEST-ONLY: outbox process-kill probe mode (`-SmushOutboxProbe enqueue|count`).
    /// Empty unless a UI test passes the flag; see `SmushHostController.runOutboxProbeForTesting`.
    public let outboxProbe: String

    public init(safeMode: Bool, demoName: String?, fixtureApps: [String] = [], outboxProbe: String = "") {
        self.safeMode = safeMode
        self.demoName = demoName
        self.fixtureApps = fixtureApps
        self.outboxProbe = outboxProbe
    }

    public static func fromEnvironment(
        arguments: [String] = CommandLine.arguments,
        defaults: UserDefaults = .standard
    ) -> LaunchOptions {
        var safeMode = defaults.bool(forKey: "SmushSafeMode")
        var demoName = defaults.string(forKey: "SmushDemo")
        var fixtureApps = [String]()
        var outboxProbe = ""

        for idx in arguments.indices {
            guard idx + 1 < arguments.count else { continue }
            let arg = arguments[idx]
            let value = arguments[idx + 1]
            if arg == "-SmushSafeMode" {
                let val = value.uppercased()
                safeMode = (val == "YES" || val == "TRUE" || val == "1")
            } else if arg == "-SmushDemo" {
                demoName = value
            }

            // TEST-ONLY launch flags: parsed in DEBUG builds only; in Release builds the
            // stored values always stay empty so a Release app cannot honour them.
            // A value starting with "-" is treated as the next flag, not as a value.
            #if DEBUG
            if arg == "-SmushFixtureApps" {
                if !value.hasPrefix("-") {
                    fixtureApps = value
                        .split(separator: ",")
                        .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
                        .filter { !$0.isEmpty }
                }
            } else if arg == "-SmushOutboxProbe" {
                if !value.hasPrefix("-") {
                    outboxProbe = value
                }
            }
            #endif
        }
        return LaunchOptions(
            safeMode: safeMode,
            demoName: demoName,
            fixtureApps: fixtureApps,
            outboxProbe: outboxProbe
        )
    }
}

public enum HostSheet: Identifiable, Sendable, Equatable {
    case menu
    case appsList
    case pairServer
    case diagnostics
    case version

    public var id: String {
        switch self {
        case .menu: return "menu"
        case .appsList: return "appsList"
        case .pairServer: return "pairServer"
        case .diagnostics: return "diagnostics"
        case .version: return "version"
        }
    }
}

private final class AlertResumeBox: @unchecked Sendable {
    private let lock = NSLock()
    private var result: Int??
    private var continuation: CheckedContinuation<Int?, Never>?

    func attach(_ cont: CheckedContinuation<Int?, Never>) {
        lock.lock()
        if let existing = result {
            lock.unlock()
            cont.resume(returning: existing)
            return
        }
        continuation = cont
        lock.unlock()
    }

    func resolve(_ value: Int?) {
        lock.lock()
        guard result == nil else {
            lock.unlock()
            return
        }
        result = .some(value)
        let cont = continuation
        continuation = nil
        lock.unlock()
        cont?.resume(returning: value)
    }

    deinit {
        resolve(nil)
    }
}

public struct HostRecordingState: Identifiable {
    public let id = UUID()
    public let appId: String
    public let maxSeconds: Int
}

public struct HostDictationState: Identifiable {
    public let id = UUID()
    public let appId: String
    public let prompt: String?
}

private final class DictationResumeBox: @unchecked Sendable {
    private let lock = NSLock()
    private var result: (cancelled: Bool, text: String?)?
    private var continuation: CheckedContinuation<(cancelled: Bool, text: String?), Never>?

    func attach(_ cont: CheckedContinuation<(cancelled: Bool, text: String?), Never>) {
        lock.lock()
        if let existing = result {
            lock.unlock()
            cont.resume(returning: existing)
            return
        }
        continuation = cont
        lock.unlock()
    }

    func resolve(_ value: (cancelled: Bool, text: String?)) {
        lock.lock()
        guard result == nil else {
            lock.unlock()
            return
        }
        result = value
        let cont = continuation
        continuation = nil
        lock.unlock()
        cont?.resume(returning: value)
    }

    deinit {
        resolve((cancelled: true, text: nil))
    }
}

@MainActor
public final class SmushHostController: ObservableObject, CapabilityHostUI {
    @Published public var isSafeMode: Bool = false
    @Published public var activeAppId: String?
    @Published public private(set) var activeInstance: AppInstance?
    @Published public var activeSheet: HostSheet?
    @Published public var cachedApps: [String] = []
    @Published public var installedApps: [ReleaseCache.CachedAppSummary] = []
    @Published public var syncStatus: String = "Not synced"
    @Published public var isSyncing: Bool = false
    @Published public var lastSyncAt: Date?

    /// TEST-ONLY: current outbox process-kill probe mode (`enqueue`/`count`) or an `error:` message;
    /// set only when the app is launched with `-SmushOutboxProbe`.
    @Published public var outboxProbeMode: String?
    @Published public var outboxProbeCount: Int = 0

    // Pairing state
    @Published public var serverURLString: String = "https://smush.local:8443"
    @Published public var expectedServerSPKIPin: String = ""
    @Published public var pairingLinkInput: String = ""
    @Published public var pairingLinkError: String?
    @Published public private(set) var observedServerSPKIPin: String?
    @Published public var pairingPhrase: String?
    @Published public var pairingHint: String?
    @Published public var pairingStatus: String = "Enter your Smush server URL to pair."
    @Published public var isPairing: Bool = false
    @Published public var pairedServerURL: String?
    @Published public private(set) var deviceKeyError: String?
    @Published public private(set) var remoteDebuggingEnabled: Bool = false
    @Published public private(set) var activeToast: HostToastState?
    @Published public private(set) var pendingAlert: HostAlertState?
    @Published public private(set) var pendingRecording: HostRecordingState?
    @Published public private(set) var pendingDictation: HostDictationState?
    @Published public private(set) var activeNavigationRoute: NavigationRoute?

    public var isRemoteDebuggingActive: Bool {
        remoteDebuggingEnabled && !isSafeMode && pairedServerURL != nil
    }

    public let profile: TreeProfile
    public let broker: CapabilityBroker
    public let releaseCache: ReleaseCache
    public let serverStore: ServerStore
    public let apiClient: APIClient
    public let deviceKey: DeviceKey?
    public let tokenCoordinator: TokenRefreshCoordinator
    public let syncService: SyncService
    public let debugSessionClient: DebugSessionClient

    private let remoteDebuggingStore: any RemoteDebuggingStore
    /// Replaced at the end of `init` with the real flusher; the placeholder exists so `self`
    /// is fully initialized before the escaping `[weak self]` capture below.
    private var outboxSuspendFlusher: OutboxSuspendFlusher = OutboxSuspendFlusher(flush: { OutboxFlushReport() })
    private var instances: [String: AppInstance] = [:]
    private var navigationStacks: [String: [NavigationRoute]] = [:]
    private var toastDismissTask: Task<Void, Never>?
    private var pendingAlertBox: AlertResumeBox?
    private var pendingDictationBox: DictationResumeBox?
    #if canImport(AVFoundation)
    private var audioRecorder: AVAudioRecorder?
    #endif
    private var recordingContinuation: CheckedContinuation<(cancelled: Bool, fileURL: URL?, durationMs: Int), Never>?
    private var recordingURL: URL?
    private var recordingTimeoutTask: Task<Void, Never>?
    private var recordingSizeTask: Task<Void, Never>?
    private var dictationTimeoutTask: Task<Void, Never>?
    private var pairingTask: Task<Void, Never>?
    private var syncTask: Task<Void, Never>?
    private var didBootstrap = false

    public init(
        profile: TreeProfile,
        broker: CapabilityBroker? = nil,
        releaseCache: ReleaseCache = ReleaseCache(),
        serverStore: ServerStore = ServerStore(),
        apiClient: APIClient = APIClient(),
        deviceKey: DeviceKey? = nil,
        deviceKeyLoader: () throws -> DeviceKey = { try DeviceKey.loadOrCreate() },
        bootTimeout: Duration = ReleaseCache.defaultBootTimeout,
        remoteDebuggingStore: (any RemoteDebuggingStore)? = nil,
        debugConfiguration: DebugSessionClient.Configuration = .default
    ) {
        let resolvedBroker = broker ?? CapabilityBroker(profile: profile)
        var resolvedKey: DeviceKey?
        var resolvedKeyError: String?
        if let deviceKey {
            resolvedKey = deviceKey
        } else {
            do {
                resolvedKey = try deviceKeyLoader()
            } catch {
                resolvedKey = nil
                resolvedKeyError = error.localizedDescription
            }
        }
        let coordinator = TokenRefreshCoordinator()

        self.profile = profile
        self.broker = resolvedBroker
        self.releaseCache = releaseCache
        self.serverStore = serverStore
        self.apiClient = apiClient
        self.deviceKey = resolvedKey
        self.deviceKeyError = resolvedKeyError
        self.tokenCoordinator = coordinator
        self.remoteDebuggingStore = remoteDebuggingStore ?? UserDefaultsRemoteDebuggingStore()
        self.syncService = SyncService(
            apiClient: apiClient,
            serverStore: serverStore,
            releaseCache: releaseCache,
            deviceKey: resolvedKey,
            tokenCoordinator: coordinator,
            profile: profile,
            bootTimeout: bootTimeout
        )
        self.debugSessionClient = DebugSessionClient(
            apiClient: apiClient,
            serverStore: serverStore,
            tokenCoordinator: coordinator,
            deviceKey: resolvedKey,
            configuration: debugConfiguration
        )
        self.debugSessionClient.setTargetProvider { [weak self] in
            guard let self else {
                return DebugTargetState(isSafeMode: true, profile: profile, appId: nil, instance: nil)
            }
            return DebugTargetState(
                isSafeMode: self.isSafeMode,
                profile: self.profile,
                appId: self.activeAppId,
                instance: self.activeInstance
            )
        }
        if let resolvedKeyError {
            self.pairingStatus = "Device key error: \(resolvedKeyError)"
            self.syncStatus = "Device key error: \(resolvedKeyError)"
        }
        self.outboxSuspendFlusher = OutboxSuspendFlusher(
            flush: { [weak self] in
                guard let self else { return OutboxFlushReport() }
                return await self.suspendFlushOutboxes()
            },
            acquireBackgroundTime: OutboxSuspendFlusher.platformBackgroundTimeProvider
        )
        Task { @MainActor [weak self] in
            guard let self else { return }
            await self.broker.setHostUI(self)
        }
    }

    public func instance(for appId: String) -> AppInstance {
        if let existing = instances[appId] {
            return existing
        }
        let created = AppInstance(broker: broker)
        instances[appId] = created
        return created
    }

    public func allInstances() -> [(appId: String, instance: AppInstance)] {
        instances
            .sorted { $0.key < $1.key }
            .map { (appId: $0.key, instance: $0.value) }
    }

    /// App to open instead of the launcher when bootstrap finishes (e.g. a capture shortcut or deep link that arrived
    /// while cached apps were still loading). Ignored if that app is not installed.
    public var preferredLaunchAppId: String?

    public func bootstrapIfNeeded(bundle: Bundle = .main) {
        guard !didBootstrap else { return }
        didBootstrap = true

        let options = LaunchOptions.fromEnvironment()
        if options.safeMode {
            enterSafeMode()
            return
        }

        // TEST-ONLY bootstrap branches (DEBUG only; the flags never parse in Release):
        // the outbox probe (NATIVE-011) and the launcher fixture path (AC-08) stop here so
        // the probe label / native app list stays on screen instead of launching an app.
        #if DEBUG
        if !options.outboxProbe.isEmpty {
            isSafeMode = false
            activeAppId = nil
            activeInstance = nil
            activeSheet = nil
            outboxProbeMode = options.outboxProbe
            outboxProbeCount = 0
            Task {
                await self.runOutboxProbeForTesting(mode: options.outboxProbe)
            }
            return
        }

        if !options.fixtureApps.isEmpty {
            isSafeMode = false
            activeAppId = nil
            activeInstance = nil
            activeSheet = nil
            Task {
                await self.seedFixtureAppsForTesting(names: options.fixtureApps, bundle: bundle)
            }
            return
        }
        #endif

        Task {
            await refreshCachedApps()
            if let session = try? await serverStore.load() {
                self.pairedServerURL = session.isPaired ? session.serverURL : nil
                self.serverURLString = session.serverURL
                self.observedServerSPKIPin = session.serverSPKIPin
                if let pin = session.serverSPKIPin, let url = URL(string: session.serverURL) {
                    try? apiClient.pinServerSPKI(pin, for: url)
                }
                if let serverId = session.serverId, !serverId.isEmpty,
                   let deviceId = session.deviceId, !deviceId.isEmpty {
                    await broker.setPairing(OutboxPairing(serverId: serverId, deviceId: deviceId))
                }
                await self.configureBrokerServerClient(isPaired: session.isPaired)
                await self.restoreRemoteDebuggingPreference(for: session)
            }
            if let demo = options.demoName {
                self.launchDemo(name: demo, from: bundle)
            } else if let preferred = self.preferredLaunchAppId,
                      self.installedApps.contains(where: { $0.appId == preferred }) {
                await self.launchCachedApp(appId: preferred)
            } else if let launcher = self.installedApps.first(where: \.isLauncher) ?? self.installedApps.first {
                await self.launchCachedApp(appId: launcher.appId)
            }
        }
    }

    public func handleScenePhase(_ phase: ScenePhase) {
        switch phase {
        case .active:
            activeInstance?.sendLifecycle(.resume)
            let options = LaunchOptions.fromEnvironment()
            guard !isSafeMode,
                  options.demoName == nil,
                  options.fixtureApps.isEmpty,
                  options.outboxProbe.isEmpty else { return }
            Task {
                guard let session = try? await serverStore.load(), session.isPaired else { return }
                if let lastSyncAt, Date().timeIntervalSince(lastSyncAt) < 5 {
                    return
                }
                await performSync()
            }
        case .inactive, .background:
            activeInstance?.sendLifecycle(.suspend)
            if phase == .background {
                // AC-23: a debug session ends when the app leaves the foreground (not on a transient .inactive).
                debugSessionClient.closeForBackground()
                Task { await outboxSuspendFlusher.handleBackground() }
            }
        @unknown default:
            break
        }
    }

    public func enterSafeMode() {
        pairingTask?.cancel()
        pairingTask = nil
        syncTask?.cancel()
        syncTask = nil
        isPairing = false
        isSyncing = false
        debugSessionClient.setEnabled(false)
        for instance in instances.values {
            instance.stop()
        }
        activeAppId = nil
        activeInstance = nil
        activeNavigationRoute = nil
        clearHostUIOverlays()
        isSafeMode = true
        activeSheet = nil
        Task {
            await refreshCachedApps()
        }
    }

    public func exitSafeMode() {
        isSafeMode = false
        Task {
            await restoreRemoteDebuggingPreference()
        }
    }

    public func returnToLauncher() {
        debugSessionClient.invalidateRefs()
        activeInstance?.sendLifecycle(.suspend)
        activeAppId = nil
        activeInstance = nil
        activeNavigationRoute = nil
        clearHostUIOverlays()
        activeSheet = nil
    }

    public func setRemoteDebuggingEnabled(_ enabled: Bool) async {
        guard let session = try? await serverStore.load(), session.isPaired else {
            remoteDebuggingEnabled = false
            debugSessionClient.setEnabled(false)
            return
        }
        if pairedServerURL == nil {
            pairedServerURL = session.serverURL
        }
        let key = DebugSessionClient.serverKey(for: session)
        remoteDebuggingStore.setEnabled(enabled, forServerKey: key)
        remoteDebuggingEnabled = enabled
        // The user toggle is an explicit start (AC-23): it may reopen a session closed for background.
        if enabled && !isSafeMode {
            debugSessionClient.startSession(explicit: true)
        } else {
            debugSessionClient.setEnabled(false)
        }
    }

    public func restoreRemoteDebuggingPreference() async {
        let session = try? await serverStore.load()
        await restoreRemoteDebuggingPreference(for: session)
    }

    private func restoreRemoteDebuggingPreference(for session: ServerSession?) async {
        guard let session, session.isPaired else {
            pairedServerURL = nil
            remoteDebuggingEnabled = false
            debugSessionClient.setEnabled(false)
            return
        }
        pairedServerURL = session.serverURL
        let key = DebugSessionClient.serverKey(for: session)
        let saved = remoteDebuggingStore.isEnabled(forServerKey: key)
        remoteDebuggingEnabled = saved
        // A restored preference never silently reopens a session that was closed for background (AC-23).
        if saved && !isSafeMode {
            await debugSessionClient.resumeAfterForeground()
        } else {
            debugSessionClient.setEnabled(false)
        }
    }

    public func refreshCachedApps() async {
        cachedApps = await releaseCache.listCachedApps()
        installedApps = await releaseCache.listAppSummaries()
    }

    /// TEST-ONLY Ed25519 trust key matching `protocol/fixtures/releases/test-signing-key.txt`
    /// (derived from public label "smush:test-signing-key:v1:TEST ONLY"; not a secret).
    nonisolated public static let demoTestOnlyTrustKey = TrustKey(
        keyId: "SOf2RF7Qf0uxhi0DAzDVzQ",
        publicKey: "4Ry0YfM0Mbq/epICGG9BkHZdHiO0RYKpjdwyVvwYnRM=",
        status: "active"
    )

    static func loadVerifiedCounterDemo(
        from bundle: Bundle,
        expectedTarget: String
    ) throws -> (source: String, manifest: ReleaseManifest) {
        let subdirs: [String?] = [
            nil,
            "Resources",
            "counter",
            "bundles/counter",
            "fixtures/bundles/counter",
            "Resources/fixtures/bundles/counter"
        ]
        guard let bundleData = resourceData(name: "bundle", ext: "js", subdirectories: subdirs, in: bundle) else {
            throw NSError(
                domain: "SmushDemo",
                code: 1,
                userInfo: [NSLocalizedDescriptionKey: "Missing demo bundle 'bundle.js'"]
            )
        }
        guard let releaseData = resourceData(name: "release.signed", ext: "json", subdirectories: subdirs, in: bundle) else {
            throw NSError(
                domain: "SmushDemo",
                code: 2,
                userInfo: [NSLocalizedDescriptionKey: "Missing signed release 'release.signed.json'"]
            )
        }
        let signedRelease = try JSONDecoder().decode(SignedRelease.self, from: releaseData)
        let trustedKeys = try ReleaseVerifier.pinnedKeyMap(pinned: [demoTestOnlyTrustKey])
        let manifest = try ReleaseVerifier.verify(
            signedRelease: signedRelease,
            trustedKeys: trustedKeys,
            expectedTarget: expectedTarget
        )
        try ReleaseVerifier.verifyObject(
            data: bundleData,
            expectedHash: manifest.entryObject,
            expectedBytes: manifest.entryBytes
        )
        return (String(decoding: bundleData, as: UTF8.self), manifest)
    }

    private static func resourceData(
        name: String,
        ext: String,
        subdirectories: [String?],
        in bundle: Bundle
    ) -> Data? {
        for sub in subdirectories {
            let url: URL?
            if let sub {
                url = bundle.url(forResource: name, withExtension: ext, subdirectory: sub)
            } else {
                url = bundle.url(forResource: name, withExtension: ext)
            }
            if let url, let data = try? Data(contentsOf: url) {
                return data
            }
        }
        return nil
    }

    /// Logical fixture names accepted by `seedFixtureAppsForTesting`, mapped onto the `fixture-<name>.js` /
    /// `fixture-<name>.signed.json` pair copied into the app bundle (see clients/apple/Fixtures/launcher).
    #if DEBUG
    static func fixtureResourceName(_ logical: String) -> String? {
        let name = logical.trimmingCharacters(in: .whitespacesAndNewlines)
        let allowed = CharacterSet.alphanumerics.union(CharacterSet(charactersIn: "-_."))
        guard !name.isEmpty, name.count <= 32,
              name.unicodeScalars.allSatisfy({ allowed.contains($0) }) else {
            return nil
        }
        return name
    }
    #endif

    /// TEST-ONLY (UI tests, AC-08 / P-12, DEBUG builds only): installs the named signed fixture releases shipped in
    /// the app bundle into the release cache, so the native launcher lists real installed apps. Envelopes are
    /// verified against the same TEST ONLY trust key the counter demo uses before staging, and every step goes
    /// through the normal `ReleaseCache` stage/boot path; nothing here runs without the `-SmushFixtureApps` launch
    /// flag, which only DEBUG builds parse.
    #if DEBUG
    public func seedFixtureAppsForTesting(names: [String], bundle: Bundle = .main) async {
        let expectedTarget = profile == .watch ? "watchos" : "ios"
        let subdirectories: [String?] = [nil, "Resources", "launcher", "Fixtures/launcher"]

        let trustedKeys: [String: Curve25519.Signing.PublicKey]
        do {
            trustedKeys = try ReleaseVerifier.pinnedKeyMap(pinned: [Self.demoTestOnlyTrustKey])
        } catch {
            syncStatus = "Fixture seeding failed: \(error.localizedDescription)"
            await refreshCachedApps()
            return
        }

        // Validate every fixture name and load+verify every fixture resource and signature BEFORE wiping any
        // local state: a bad name, missing file, or failing verification must never wipe the user's data.
        struct VerifiedFixture {
            let signedRelease: SignedRelease
            let manifest: ReleaseManifest
            let entryData: Data
        }
        var verified: [VerifiedFixture] = []
        for logical in names {
            guard let fixture = Self.fixtureResourceName(logical) else {
                syncStatus = "Fixture seeding failed: rejected name '\(logical)'"
                await refreshCachedApps()
                return
            }
            guard
                let signedData = Self.resourceData(
                    name: "fixture-\(fixture).signed", ext: "json", subdirectories: subdirectories, in: bundle),
                let entryData = Self.resourceData(
                    name: "fixture-\(fixture)", ext: "js", subdirectories: subdirectories, in: bundle)
            else {
                syncStatus = "Fixture seeding failed: missing fixture '\(fixture)'"
                await refreshCachedApps()
                return
            }
            do {
                let signedRelease = try JSONDecoder().decode(SignedRelease.self, from: signedData)
                let manifest = try ReleaseVerifier.verify(
                    signedRelease: signedRelease,
                    trustedKeys: trustedKeys,
                    expectedTarget: expectedTarget
                )
                try ReleaseVerifier.verifyObject(
                    data: entryData,
                    expectedHash: manifest.entryObject,
                    expectedBytes: manifest.entryBytes
                )
                verified.append(VerifiedFixture(signedRelease: signedRelease, manifest: manifest, entryData: entryData))
            } catch {
                syncStatus = "Fixture seeding failed: \(error.localizedDescription)"
                await refreshCachedApps()
                return
            }
        }

        // Only now that every fixture verified: start from a completely clean slate so cached apps, active-app
        // state, or failure journals from earlier tests on a shared simulator cannot leak into this launch.
        debugSessionClient.invalidateRefs()
        for instance in instances.values {
            instance.stop()
        }
        instances.removeAll()
        activeAppId = nil
        activeInstance = nil
        activeSheet = nil
        isSafeMode = false
        try? await broker.wipeAllStorage()
        try? await releaseCache.wipeAll()

        // Stage each verified fixture through the normal stage/boot path.
        for fixture in verified {
            do {
                try await releaseCache.wipeApp(appId: fixture.manifest.appId)
                try await releaseCache.stageAndActivate(
                    signedRelease: fixture.signedRelease,
                    objects: [fixture.manifest.entryObject: fixture.entryData],
                    trustedKeys: trustedKeys,
                    expectedTarget: expectedTarget
                )
            } catch {
                syncStatus = "Fixture seeding failed: \(error.localizedDescription)"
                await refreshCachedApps()
                return
            }
        }
        await refreshCachedApps()
    }
    #endif

    /// TEST-ONLY (UI tests, NATIVE-011, DEBUG builds only): exercises the app's real persistent outbox — the same
    /// `outbox.sqlite` the host's broker opens in `CapabilityBroker.resolveOutbox` — without
    /// contacting any server. `enqueue` appends one entry under a fixed idempotency key (so a
    /// repeated enqueue cannot grow the count); `count` reads the persisted pending count. Both
    /// publish `outbox-pending: N` for the `outbox-probe` label; nothing here syncs or launches apps.
    #if DEBUG
    public func runOutboxProbeForTesting(mode: String) async {
        let appId = "dev.smush.outbox-probe"
        let pairing = OutboxPairing(serverId: "outbox-probe-server", deviceId: "outbox-probe-device")
        let idempotencyKey = "smush-outbox-probe-1"

        do {
            let dbURL = broker.baseDirectory.appendingPathComponent("outbox.sqlite", isDirectory: false)
            let store = try SQLiteOutboxStore(dbURL: dbURL)
            defer { store.close() }
            if mode == "enqueue" {
                let outbox = Outbox(store: store)
                _ = try await outbox.enqueue(
                    appId: appId,
                    pairing: pairing,
                    generation: 1,
                    operation: "jobs.submit",
                    payload: "{\"probe\":\"smush-outbox-process-kill\"}",
                    idempotencyKey: idempotencyKey
                )
            }
            outboxProbeCount = try store.transaction { tx in
                try tx.all().filter { $0.status == .pending || $0.status == .sending }.count
            }
        } catch {
            outboxProbeCount = 0
            outboxProbeMode = "error: \(error.localizedDescription)"
        }
    }
    #endif

    public func launchDemo(name: String, from bundle: Bundle = .main) {
        guard !isSafeMode else { return }
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)

        let source: String
        let filename: String
        let appId: String
        let generation: Int
        let appUuid: String?

        if trimmed == "counter" {
            let expectedTarget = profile == .watch ? "watchos" : "ios"
            do {
                let verified = try Self.loadVerifiedCounterDemo(from: bundle, expectedTarget: expectedTarget)
                source = verified.source
                filename = "bundle.js"
                appId = verified.manifest.appId
                generation = verified.manifest.generation
                appUuid = verified.manifest.appUuid
            } catch {
                syncStatus = "Demo verification failed: \(error.localizedDescription)"
                return
            }
        } else {
            guard let url = bundle.url(forResource: trimmed, withExtension: "js")
                ?? bundle.url(forResource: trimmed, withExtension: "js", subdirectory: "Resources"),
                  let data = try? Data(contentsOf: url) else {
                syncStatus = "Missing demo bundle '\(trimmed).js'"
                return
            }
            source = String(decoding: data, as: UTF8.self)
            filename = "\(trimmed).js"
            appId = "dev.smush.demo.\(trimmed)"
            generation = 1
            appUuid = nil
        }

        if let prevId = activeAppId, prevId != appId {
            instances[prevId]?.sendLifecycle(.suspend)
        }
        debugSessionClient.invalidateRefs()
        let targetInstance = instance(for: appId)
        activeAppId = appId
        activeInstance = targetInstance
        activeSheet = nil
        navigationStacks[appId] = [NavigationRoute(screen: "root")]
        activeNavigationRoute = navigationStacks[appId]?.last
        clearHostUIOverlays()

        let context = CapabilityBroker.AppContext(
            appId: appId,
            deviceId: "demo-device",
            generation: generation,
            grantedCapabilities: ["storage.local", "storage", "haptics", "log", "device"],
            appUuid: appUuid
        )
        targetInstance.load(
            bundleSource: source,
            filename: filename,
            context: context,
            profile: profile
        )
    }

    public func launchCachedApp(appId: String) async {
        guard !isSafeMode else { return }
        if let prevId = activeAppId, prevId != appId {
            instances[prevId]?.sendLifecycle(.suspend)
        }
        debugSessionClient.invalidateRefs()
        let targetInstance = instance(for: appId)
        activeAppId = appId
        activeInstance = targetInstance
        activeSheet = nil
        clearHostUIOverlays()

        let session: ServerSession?
        let trustedKeys: [String: Curve25519.Signing.PublicKey]?
        do {
            session = try await serverStore.load()
            trustedKeys = try session.map { try ReleaseVerifier.pinnedKeyMap(pinned: $0.trustKeys) }
        } catch {
            syncStatus = "Failed to load trust root: \(error.localizedDescription)"
            activeAppId = nil
            activeInstance = nil
            return
        }
        if let serverId = session?.serverId, !serverId.isEmpty,
           let deviceId = session?.deviceId, !deviceId.isEmpty {
            await broker.setPairing(OutboxPairing(serverId: serverId, deviceId: deviceId))
        }
        await configureBrokerServerClient(isPaired: session?.isPaired == true)

        if case .running = targetInstance.state,
           targetInstance.currentAppId == appId,
           targetInstance.tree != nil {
            let appState = try? await releaseCache.state(for: appId)
            let latestGen = appState?.currentGeneration
            if latestGen == targetInstance.currentGeneration {
                if let currentGrants = try? await releaseCache.grants(for: appId) {
                    let grantedSet = Set(currentGrants)
                    targetInstance.updateGrantedCapabilities(grantedSet)
                    await broker.setGrants(grantedSet, for: appId)
                }
                targetInstance.updatePairing(
                    serverId: session?.serverId,
                    deviceId: session?.deviceId,
                    appUuid: appState?.appUuid
                )
                if navigationStacks[appId]?.isEmpty ?? true {
                    navigationStacks[appId] = [NavigationRoute(screen: "root")]
                }
                activeNavigationRoute = navigationStacks[appId]?.last
                targetInstance.sendLifecycle(.resume)
                return
            }
        }

        navigationStacks[appId] = [NavigationRoute(screen: "root")]
        activeNavigationRoute = navigationStacks[appId]?.last

        let deviceId = session?.deviceId ?? "local-device"
        do {
            let report = try await releaseCache.bootWithWatchdogReport(
                appId: appId,
                into: targetInstance,
                profile: profile,
                deviceId: deviceId,
                serverId: session?.serverId,
                trustedKeys: trustedKeys
            )
            await refreshCachedApps()
            switch report.outcome {
            case .healthy:
                break
            case .rolledBack(let failedGen, let reason, let fallback):
                syncStatus = "Gen \(failedGen) failed (\(reason)); rolled back to gen \(fallback.manifest.generation)"
            case .failed(_, let reason):
                syncStatus = "Failed to launch \(appId): \(reason)"
                activeAppId = nil
                activeInstance = nil
            case .none:
                syncStatus = "No healthy release for \(appId)"
                activeAppId = nil
                activeInstance = nil
            }
        } catch {
            syncStatus = "Failed to launch \(appId): \(error.localizedDescription)"
            activeAppId = nil
            activeInstance = nil
            // A thrown boot can still have recorded a failed generation: refresh so its fallback note shows.
            await refreshCachedApps()
        }
    }

    public func applyPairingQROrThrow(_ text: String) throws {
        let parsed = try PairingQR.parse(text)
        serverURLString = parsed.url.absoluteString
        expectedServerSPKIPin = parsed.spkiPin
        pairingLinkError = nil
        pairingPhrase = nil
        pairingHint = nil
        observedServerSPKIPin = nil
        pairingStatus = "Pairing details loaded from QR. Tap Start Pairing to continue."
    }

    @discardableResult
    public func applyPairingQR(_ text: String) -> Bool {
        do {
            try applyPairingQROrThrow(text)
            return true
        } catch {
            pairingLinkError = error.localizedDescription
            return false
        }
    }

    public func startPairing() {
        pairingTask?.cancel()
        pairingTask = Task { [weak self] in
            guard let self else { return }
            _ = await self.performPairing()
        }
    }

    @discardableResult
    public func performPairing() async -> Bool {
        guard let deviceKey else {
            pairingStatus = deviceKeyError ?? "Persistent device identity key unavailable"
            return false
        }

        let trimmedURL = serverURLString.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let baseURL = URL(string: trimmedURL),
              let scheme = baseURL.scheme?.lowercased(),
              let host = baseURL.host, !host.isEmpty else {
            pairingStatus = "Invalid server URL (must start with https://)"
            return false
        }
        guard scheme == "https" else {
            pairingStatus = "HTTPS is required for all server endpoints (http:// is not allowed)"
            return false
        }

        isPairing = true
        pairingPhrase = nil
        pairingHint = nil
        observedServerSPKIPin = nil
        pairingStatus = "Contacting server..."

        let platform = profile == .watch ? "watchos" : "ios"
        let label = profile == .watch ? "Apple Watch" : "iPhone"
        let expectedPin = expectedServerSPKIPin.trimmingCharacters(in: .whitespacesAndNewlines)

        do {
            try apiClient.beginPairingBootstrap(
                for: baseURL,
                expectedPin: expectedPin.isEmpty ? nil : expectedPin
            )
            let start = try await apiClient.startEnrollment(
                baseURL: baseURL,
                key: deviceKey,
                label: label,
                platform: platform
            )
            let pinnedSPKI = apiClient.pinnedServerSPKI(for: baseURL) ?? (expectedPin.isEmpty ? nil : expectedPin)
            self.observedServerSPKIPin = pinnedSPKI
            self.pairingPhrase = start.userPhrase
            self.pairingHint = start.verificationHint
            self.pairingStatus = "Verify phrase and server certificate fingerprint, polling..."

            var pollInterval = max(1, start.interval)
            while !Task.isCancelled {
                try await Task.sleep(for: .seconds(pollInterval))
                let poll = try await apiClient.pollEnrollment(
                    baseURL: baseURL,
                    key: deviceKey,
                    deviceCode: start.deviceCode
                )
                switch poll {
                case .approved(let approved):
                    let expiresAt = approved.expiresIn.map { Date().addingTimeInterval(TimeInterval($0)) }
                    let session = ServerSession(
                        serverURL: baseURL.absoluteString,
                        serverId: approved.serverId ?? start.serverId,
                        deviceId: approved.deviceId,
                        accessToken: approved.accessToken,
                        refreshToken: approved.refreshToken,
                        accessTokenExpiresAt: expiresAt,
                        trustKeys: approved.trustRoot,
                        serverSPKIPin: self.observedServerSPKIPin
                    )
                    try await serverStore.save(session)
                    if let serverId = session.serverId, !serverId.isEmpty,
                       let deviceId = session.deviceId, !deviceId.isEmpty {
                        await broker.setPairing(OutboxPairing(serverId: serverId, deviceId: deviceId))
                    }
                    await self.configureBrokerServerClient(isPaired: session.isPaired)
                    self.pairedServerURL = baseURL.absoluteString
                    self.pairingStatus = "Paired as \(approved.deviceId)"
                    self.isPairing = false
                    await self.restoreRemoteDebuggingPreference(for: session)
                    return true

                case .denied(let msg):
                    self.pairingStatus = msg ?? "Enrollment denied by administrator"
                    self.isPairing = false
                    return false

                case .expired(let msg):
                    self.pairingStatus = msg ?? "Enrollment expired; try again"
                    self.isPairing = false
                    return false

                case .slowDown:
                    pollInterval += 5
                    self.pairingStatus = "Waiting for approval (slowing poll to \(pollInterval)s)..."

                case .pending:
                    self.pairingStatus = "Waiting for approval..."
                }
            }
            self.isPairing = false
            return false
        } catch is CancellationError {
            self.isPairing = false
            self.pairingStatus = "Pairing cancelled"
            return false
        } catch {
            self.isPairing = false
            self.pairingStatus = "Pairing error: \(error.localizedDescription)"
            return false
        }
    }

    public func cancelPairing() {
        pairingTask?.cancel()
        pairingTask = nil
        isPairing = false
    }

    public func syncNow() {
        syncTask?.cancel()
        syncTask = Task { [weak self] in
            await self?.performSync()
        }
    }

    /// Bounded suspend-time flush of pending durable outbox items (NATIVE-011, AC-11). Invoked
    /// only from the `OutboxSuspendFlusher` background cycle: it suspends on the main actor
    /// (never blocks it); outbox bookkeeping and network I/O run on the outbox actor and
    /// URLSession queues. Skips entirely when not paired, in safe mode, or without a device key.
    func suspendFlushOutboxes() async -> OutboxFlushReport {
        if isSafeMode { return OutboxFlushReport() }
        guard let deviceKey else { return OutboxFlushReport() }
        guard let session = try? await serverStore.load(), session.isPaired,
              let serverId = session.serverId, !serverId.isEmpty else {
            return OutboxFlushReport()
        }
        let deviceId = session.deviceId ?? "local-device"
        let pairing = OutboxPairing(serverId: serverId, deviceId: deviceId)

        // All app instances share the host broker, hence one outbox (`outbox.sqlite`).
        guard let box = try? await broker.configuredOutbox() else {
            return OutboxFlushReport()
        }

        let cache = self.releaseCache
        let api = self.apiClient
        let store = self.serverStore
        let coordinator = self.tokenCoordinator
        let key = deviceKey

        let report = try? await box.flush(
            pairing: pairing,
            generation: { appId in
                (try? await cache.state(for: appId))?.currentGeneration
            },
            allowed: { appId, operation in
                let grants = (try? await cache.policyGrants(
                    for: appId, deviceId: deviceId, now: Date()
                )) ?? []
                return Outbox.isOperationAllowed(operation: operation, grants: grants)
            },
            send: { item in
                let cachedAppUuid: String? = item.appUuid == nil
                    ? (try? await cache.state(for: item.appId))?.appUuid
                    : nil
                let resolvedAppUuid = item.appUuid ?? cachedAppUuid
                try await coordinator.executeWithRefresh(
                    apiClient: api,
                    serverStore: store,
                    key: key
                ) { baseURL, accessToken in
                    try await OutboxReplayHTTP.send(
                        item: item,
                        appUuid: resolvedAppUuid,
                        baseURL: baseURL,
                        accessToken: accessToken,
                        deviceKey: key,
                        apiClient: api
                    )
                }
            }
        )
        return report ?? OutboxFlushReport()
    }

    @discardableResult
    public func performSync(bootTimeout: Duration? = nil) async -> SyncReport? {
        guard !isSafeMode else {
            syncStatus = "Sync disabled in Safe Mode"
            return nil
        }
        guard deviceKey != nil else {
            syncStatus = deviceKeyError ?? "Persistent device identity key unavailable"
            return nil
        }
        guard !isSyncing else { return nil }
        isSyncing = true
        defer { isSyncing = false }

        do {
            guard let session = try await serverStore.load(), session.isPaired else {
                syncStatus = "Not paired with a server"
                return nil
            }
            if let pin = session.serverSPKIPin, let baseURL = URL(string: session.serverURL) {
                try apiClient.pinServerSPKI(pin, for: baseURL)
            }
        } catch {
            syncStatus = "Sync failed: \(error.localizedDescription)"
            return nil
        }

        do {
            let report = try await syncService.syncAll(
                instanceProvider: { [weak self] appId in
                    guard let self else { return AppInstance() }
                    return self.instance(for: appId)
                },
                activeAppId: { [weak self] in
                    self?.activeAppId
                },
                bootTimeout: bootTimeout
            )
            await refreshCachedApps()
            lastSyncAt = Date()

            let activated = report.apps.filter {
                if case .activated = $0.status { return true }
                return false
            }.count
            let rolledBack = report.apps.filter {
                if case .rolledBack = $0.status { return true }
                return false
            }.count
            let failed = report.apps.filter {
                if case .failed = $0.status { return true }
                return false
            }.count

            if rolledBack > 0 || failed > 0 {
                syncStatus = "Synced \(report.apps.count): \(activated) updated, \(rolledBack) rolled back, \(failed) failed"
            } else {
                syncStatus = "Synced \(report.apps.count) app(s) (\(activated) updated)"
            }
            return report
        } catch {
            syncStatus = "Sync failed: \(error.localizedDescription)"
            return nil
        }
    }

    public func wipeStorage(for appId: String) async {
        instances[appId]?.stop()
        instances.removeValue(forKey: appId)
        navigationStacks.removeValue(forKey: appId)
        if activeToast?.appId == appId {
            toastDismissTask?.cancel()
            toastDismissTask = nil
            activeToast = nil
        }
        if pendingAlert?.appId == appId {
            resolvePendingAlert(index: nil)
        }
        if activeAppId == appId {
            activeAppId = nil
            activeInstance = nil
            activeNavigationRoute = nil
        }
        do {
            try await broker.wipeStorage(appId: appId)
            syncStatus = "Wiped storage for \(appId)"
        } catch {
            syncStatus = "Wipe failed: \(error.localizedDescription)"
        }
    }

    public func wipeAllLocalData() async {
        pairingTask?.cancel()
        syncTask?.cancel()
        debugSessionClient.setEnabled(false)
        remoteDebuggingEnabled = false
        remoteDebuggingStore.clearAll()
        for instance in instances.values {
            instance.stop()
        }
        instances.removeAll()
        navigationStacks.removeAll()
        activeAppId = nil
        activeInstance = nil
        activeNavigationRoute = nil
        clearHostUIOverlays()
        pairedServerURL = nil
        pairingPhrase = nil
        pairingHint = nil
        observedServerSPKIPin = nil
        pairingLinkInput = ""
        pairingLinkError = nil
        lastSyncAt = nil

        apiClient.clearPinnedServerSPKI()
        await broker.setPairing(nil)
        await broker.setServerClient(nil)
        try? await broker.wipeAllStorage()
        try? await releaseCache.wipeAll()
        try? await serverStore.wipeCredentials()
        await refreshCachedApps()
        syncStatus = "Wiped all local app data and credentials"
        pairingStatus = "Enter your Smush server URL to pair."
    }

    private func configureBrokerServerClient(isPaired: Bool) async {
        if isPaired, let client = syncService.makeServerCapabilityClient() {
            await broker.setServerClient(client)
        } else {
            await broker.setServerClient(nil)
        }
    }

    // MARK: - CapabilityHostUI

    public func navigationStack(for appId: String) -> [NavigationRoute] {
        navigationStacks[appId] ?? []
    }

    public func showToast(appId: String, text: String, durationMs: Int?) {
        toastDismissTask?.cancel()
        let toast = HostToastState(appId: appId, text: text)
        activeToast = toast
        let clampedMs = max(500, min(durationMs ?? 2500, 10_000))
        toastDismissTask = Task { @MainActor [weak self] in
            try? await Task.sleep(for: .milliseconds(clampedMs))
            guard !Task.isCancelled else { return }
            if self?.activeToast?.id == toast.id {
                self?.activeToast = nil
            }
        }
    }

    public func showAlert(appId: String, title: String, message: String?, buttons: [String]) async -> Int? {
        if pendingAlertBox != nil {
            resolvePendingAlert(index: nil)
        }
        let effectiveButtons = buttons.isEmpty ? ["OK"] : Array(buttons.prefix(3))
        let box = AlertResumeBox()
        pendingAlertBox = box
        pendingAlert = HostAlertState(
            appId: appId,
            title: title,
            message: message,
            buttons: effectiveButtons
        )
        return await withCheckedContinuation { continuation in
            box.attach(continuation)
        }
    }

    public func resolvePendingAlert(index: Int?) {
        let validIndex: Int?
        if let index, let count = pendingAlert?.buttons.count, (0..<count).contains(index) {
            validIndex = index
        } else {
            validIndex = nil
        }
        let box = pendingAlertBox
        pendingAlert = nil
        pendingAlertBox = nil
        box?.resolve(validIndex)
    }

    public func record(appId: String, maxSeconds: Int, maxBytes: Int) async -> (cancelled: Bool, fileURL: URL?, durationMs: Int) {
        #if canImport(AVFoundation) && (os(iOS) || os(watchOS))
        let permitted = await withCheckedContinuation { continuation in
            AVAudioApplication.requestRecordPermission { granted in continuation.resume(returning: granted) }
        }
        guard permitted else { return (true, nil, 0) }
        resolvePendingRecording(cancelled: true)
        let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString + ".m4a")
        do {
            let session = AVAudioSession.sharedInstance()
            try session.setCategory(.record, mode: .default)
            try session.setActive(true)
            let recorder = try AVAudioRecorder(url: url, settings: [
                AVFormatIDKey: Int(kAudioFormatMPEG4AAC), AVSampleRateKey: 22050,
                AVNumberOfChannelsKey: 1, AVEncoderAudioQualityKey: AVAudioQuality.medium.rawValue
            ])
            guard recorder.record() else {
                try? FileManager.default.removeItem(at: url)
                return (true, nil, 0)
            }
            audioRecorder = recorder
            recordingURL = url
            let state = HostRecordingState(appId: appId, maxSeconds: maxSeconds)
            pendingRecording = state
            recordingTimeoutTask = Task { @MainActor [weak self] in
                try? await Task.sleep(for: .seconds(maxSeconds))
                guard !Task.isCancelled, self?.pendingRecording?.id == state.id else { return }
                self?.resolvePendingRecording(cancelled: false)
            }
            recordingSizeTask = Task { @MainActor [weak self] in
                while !Task.isCancelled {
                    try? await Task.sleep(for: .milliseconds(250))
                    guard !Task.isCancelled, self?.pendingRecording?.id == state.id else { return }
                    let attributes = try? FileManager.default.attributesOfItem(atPath: url.path)
                    let size = (attributes?[.size] as? NSNumber)?.intValue ?? 0
                    if size >= maxBytes {
                        self?.resolvePendingRecording(cancelled: false)
                        return
                    }
                }
            }
            return await withCheckedContinuation { recordingContinuation = $0 }
        } catch {
            try? FileManager.default.removeItem(at: url)
            return (true, nil, 0)
        }
        #else
        return (true, nil, 0)
        #endif
    }

    public func resolvePendingRecording(cancelled: Bool) {
        guard let continuation = recordingContinuation, let url = recordingURL else { return }
        recordingTimeoutTask?.cancel()
        recordingTimeoutTask = nil
        recordingSizeTask?.cancel()
        recordingSizeTask = nil
        #if canImport(AVFoundation)
        let duration = Int((audioRecorder?.currentTime ?? 0) * 1000)
        audioRecorder?.stop()
        audioRecorder = nil
        #else
        let duration = 0
        #endif
        recordingContinuation = nil
        recordingURL = nil
        pendingRecording = nil
        continuation.resume(returning: (cancelled, url, duration))
    }

    public func dictate(appId: String, prompt: String?, maxSeconds: Int) async -> (cancelled: Bool, text: String?) {
        resolvePendingDictation(text: nil)
        let box = DictationResumeBox()
        let state = HostDictationState(appId: appId, prompt: prompt)
        pendingDictationBox = box
        pendingDictation = state
        dictationTimeoutTask = Task { @MainActor [weak self] in
            try? await Task.sleep(for: .seconds(max(1, maxSeconds)))
            guard !Task.isCancelled, self?.pendingDictation?.id == state.id else { return }
            self?.resolvePendingDictation(text: nil)
        }
        return await withCheckedContinuation { continuation in box.attach(continuation) }
    }

    public func resolvePendingDictation(text: String?) {
        dictationTimeoutTask?.cancel()
        dictationTimeoutTask = nil
        let box = pendingDictationBox
        pendingDictation = nil
        pendingDictationBox = nil
        box?.resolve((cancelled: text == nil, text: text))
    }

    public func navigate(appId: String, action: NavigationAction) async throws -> JSONValue {
        var stack = navigationStacks[appId] ?? [NavigationRoute(screen: "root")]
        if stack.isEmpty {
            stack = [NavigationRoute(screen: "root")]
        }

        switch action {
        case .push(let screen, let params):
            guard stack.count < 16 else {
                throw SmushError(code: .INVALID_ARGUMENT, message: "Navigation stack depth cannot exceed 16")
            }
            let route = NavigationRoute(screen: screen, params: params)
            stack.append(route)
            navigationStacks[appId] = stack
            if activeAppId == appId {
                activeNavigationRoute = route
            }
            return .object([
                "screen": .string(screen),
                "depth": .number(Double(stack.count))
            ])

        case .replace(let screen, let params):
            let route = NavigationRoute(screen: screen, params: params)
            stack[stack.count - 1] = route
            navigationStacks[appId] = stack
            if activeAppId == appId {
                activeNavigationRoute = route
            }
            return .object([
                "screen": .string(screen),
                "depth": .number(Double(stack.count))
            ])

        case .pop:
            if stack.count > 1 {
                stack.removeLast()
                navigationStacks[appId] = stack
                let top = stack[stack.count - 1]
                if activeAppId == appId {
                    activeNavigationRoute = top
                }
                return .object([
                    "canPop": .bool(true),
                    "screen": .string(top.screen)
                ])
            }
            navigationStacks[appId] = stack
            let top = stack[0]
            if activeAppId == appId {
                activeNavigationRoute = top
            }
            return .object([
                "canPop": .bool(false),
                "screen": .string(top.screen)
            ])
        }
    }

    public func openApp(appId: String, targetAppId: String) async throws {
        _ = appId
        guard !isSafeMode else {
            throw SmushError(code: .UNAVAILABLE, message: "Cannot open apps in Safe Mode")
        }
        if !installedApps.contains(where: { $0.appId == targetAppId }) {
            await refreshCachedApps()
        }
        guard installedApps.contains(where: { $0.appId == targetAppId }) else {
            throw SmushError(code: .NOT_FOUND, message: "App not installed: \(targetAppId)")
        }
        await launchCachedApp(appId: targetAppId)
        guard activeAppId == targetAppId else {
            throw SmushError(code: .UNAVAILABLE, message: syncStatus)
        }
    }

    public func listInstalledApps() -> [JSONValue] {
        var result: [JSONValue] = []
        result.reserveCapacity(min(installedApps.count, 256))
        for summary in installedApps {
            guard let generation = summary.currentGeneration, generation >= 1 else {
                continue
            }
            let trimmedName = summary.displayName.trimmingCharacters(in: .whitespacesAndNewlines)
            let name = String((trimmedName.isEmpty ? summary.appId : trimmedName).prefix(128))
            result.append(.object([
                "appId": .string(summary.appId),
                "name": .string(name),
                "generation": .number(Double(generation))
            ]))
            if result.count >= 256 {
                break
            }
        }
        return result
    }

    private func clearHostUIOverlays() {
        toastDismissTask?.cancel()
        toastDismissTask = nil
        activeToast = nil
        resolvePendingAlert(index: nil)
        resolvePendingDictation(text: nil)
    }
}

@MainActor
public struct TrustedHostRootView: View {
    @ObservedObject public var controller: SmushHostController
    @State private var dictationText = ""

    public init(controller: SmushHostController) {
        self.controller = controller
    }

    private var toolbarPlacement: ToolbarItemPlacement {
        #if os(macOS)
        return .automatic
        #else
        return .topBarTrailing
        #endif
    }

    private var alertIsPresentedBinding: Binding<Bool> {
        Binding(
            get: { controller.pendingAlert != nil },
            set: { isPresented in
                if !isPresented {
                    controller.resolvePendingAlert(index: nil)
                }
            }
        )
    }

    public var body: some View {
        NavigationStack {
            VStack(spacing: 0) {
                if controller.isRemoteDebuggingActive {
                    RemoteDebuggingBannerView()
                }
                mainContent
            }
            .overlay(alignment: .bottom) {
                if let toast = controller.activeToast {
                    Text(toast.text)
                        .font(.caption.weight(.medium))
                        .foregroundStyle(.white)
                        .padding(.horizontal, 12)
                        .padding(.vertical, 8)
                        .background(Color.black.opacity(0.8), in: Capsule())
                        .padding(.bottom, 12)
                        .padding(.horizontal, 16)
                        .transition(.move(edge: .bottom).combined(with: .opacity))
                        .allowsHitTesting(false)
                        .accessibilityIdentifier("smush-host-toast")
                }
            }
            .animation(.easeInOut(duration: 0.2), value: controller.activeToast)
            .toolbar {
                    ToolbarItem(placement: toolbarPlacement) {
                        Button {
                            controller.activeSheet = .menu
                        } label: {
                            Text("ⓢ")
                                .font(.headline)
                        }
                        .accessibilityLabel("Smush Trusted Menu")
                        .accessibilityIdentifier("smush-trusted-menu-button")
                    }
                }
        }
        .alert(
            controller.pendingAlert?.title ?? "",
            isPresented: alertIsPresentedBinding,
            presenting: controller.pendingAlert
        ) { alertState in
            ForEach(Array(alertState.buttons.enumerated()), id: \.offset) { index, label in
                Button(label) {
                    controller.resolvePendingAlert(index: index)
                }
            }
        } message: { alertState in
            if let message = alertState.message, !message.isEmpty {
                Text(message)
            }
        }
        .sheet(item: Binding(
            get: { controller.pendingDictation },
            set: { if $0 == nil { controller.resolvePendingDictation(text: nil) } }
        )) { dictation in
            NavigationStack {
                VStack {
                    TextField(dictation.prompt ?? "Enter text", text: $dictationText)
                        .accessibilityIdentifier("voice-dictate-field")
                    Button("Done") { controller.resolvePendingDictation(text: dictationText) }
                        .accessibilityIdentifier("voice-dictate-done")
                    Button("Cancel") { controller.resolvePendingDictation(text: nil) }
                        .accessibilityIdentifier("voice-dictate-cancel")
                }
                .padding()
                .onAppear { dictationText = "" }
            }
        }
        .sheet(item: Binding(
            get: { controller.pendingRecording },
            set: { if $0 == nil { controller.resolvePendingRecording(cancelled: true) } }
        )) { recording in
            VStack {
                Text("Recording audio (up to \(recording.maxSeconds) seconds)")
                Button("Stop") { controller.resolvePendingRecording(cancelled: false) }
                    .accessibilityIdentifier("voice-record-stop")
                Button("Cancel") { controller.resolvePendingRecording(cancelled: true) }
                    .accessibilityIdentifier("voice-record-cancel")
            }.padding()
        }
        .sheet(item: $controller.activeSheet) { sheet in
            NavigationStack {
                sheetBody(for: sheet)
                    .toolbar {
                        ToolbarItem(placement: .cancellationAction) {
                            Button("Close") {
                                controller.activeSheet = nil
                            }
                            .accessibilityIdentifier("smush-sheet-close")
                        }
                    }
            }
        }
        .onAppear {
            controller.bootstrapIfNeeded()
        }
    }

    @ViewBuilder
    private var mainContent: some View {
        // TEST-ONLY probe screen (DEBUG only; `outboxProbeMode` is never set in Release).
        #if DEBUG
        if controller.outboxProbeMode != nil {
            OutboxProbeView(mode: controller.outboxProbeMode ?? "", count: controller.outboxProbeCount)
        } else {
            hostContentView
        }
        #else
        hostContentView
        #endif
    }

    @ViewBuilder
    private var hostContentView: some View {
        if controller.isSafeMode {
            SafeModeAppsListView(controller: controller)
        } else if let instance = controller.activeInstance {
            ActiveAppContentView(controller: controller, appInstance: instance)
        } else {
            NativeAppsListView(controller: controller)
        }
    }

    @ViewBuilder
    private func sheetBody(for sheet: HostSheet) -> some View {
        switch sheet {
        case .menu:
            TrustedMenuView(controller: controller)
        case .appsList:
            NativeAppsListView(controller: controller)
        case .pairServer:
            PairingView(controller: controller)
        case .diagnostics:
            DiagnosticsView(controller: controller)
        case .version:
            VersionView()
        }
    }
}

@MainActor
private struct ActiveAppContentView: View {
    @ObservedObject var controller: SmushHostController
    @ObservedObject var appInstance: AppInstance

    var body: some View {
        if let tree = appInstance.tree {
            UiTreeView(tree: tree, assetsBaseURL: appInstance.assetsBaseURL) { event in
                Task { @MainActor in
                    appInstance.dispatch(event)
                }
            }
        } else if case .loading = appInstance.state {
            VStack(spacing: 8) {
                ProgressView()
                Text("Loading app...")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .padding()
        } else if case .failed(let reason) = appInstance.state {
            VStack(spacing: 8) {
                Image(systemName: "exclamationmark.triangle")
                    .foregroundStyle(.orange)
                Text("App Error")
                    .font(.headline)
                Text(reason)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
                Button("Safe Mode Apps") {
                    controller.enterSafeMode()
                }
                .accessibilityIdentifier("enter-safe-mode-button")
            }
            .padding()
        } else {
            NativeAppsListView(controller: controller)
        }
    }
}

private struct TrustedMenuView: View {
    @ObservedObject var controller: SmushHostController
    @State private var confirmWipeApp = false
    @State private var confirmWipeAll = false

    var body: some View {
        List {
            Button("Apps List") {
                controller.activeSheet = .appsList
            }
            .accessibilityIdentifier("menu-apps-list")

            if controller.activeAppId != nil {
                Button("Launcher Home") {
                    controller.returnToLauncher()
                }
                .accessibilityIdentifier("menu-launcher-home")
            }

            Button(controller.isSafeMode ? "Exit Safe Mode" : "Safe Mode") {
                if controller.isSafeMode {
                    controller.exitSafeMode()
                    controller.activeSheet = nil
                } else {
                    controller.enterSafeMode()
                }
            }
            .accessibilityIdentifier("menu-safe-mode")

            Button("Pair Server") {
                controller.activeSheet = .pairServer
            }
            .accessibilityIdentifier("menu-pair-server")

            Button(controller.isSyncing ? "Syncing..." : "Sync Now") {
                controller.syncNow()
            }
            .disabled(controller.isSyncing || controller.isSafeMode)
            .accessibilityIdentifier("menu-sync-now")

            Button("Diagnostics") {
                controller.activeSheet = .diagnostics
            }
            .accessibilityIdentifier("menu-diagnostics")

            Button("Version") {
                controller.activeSheet = .version
            }
            .accessibilityIdentifier("menu-version")

            Section("Developer") {
                Toggle(
                    "Remote debugging",
                    isOn: Binding(
                        get: { controller.remoteDebuggingEnabled },
                        set: { enabled in
                            Task {
                                await controller.setRemoteDebuggingEnabled(enabled)
                            }
                        }
                    )
                )
                .disabled(controller.isSafeMode || controller.pairedServerURL == nil)
                .accessibilityIdentifier("menu-remote-debugging")
            }

            if let activeAppId = controller.activeAppId {
                Section("Storage") {
                    Button("Wipe Active App Data", role: .destructive) {
                        confirmWipeApp = true
                    }
                    .accessibilityIdentifier("menu-wipe-app")
                    .confirmationDialog(
                        "Wipe local storage for \(activeAppId)?",
                        isPresented: $confirmWipeApp,
                        titleVisibility: .visible
                    ) {
                        Button("Wipe App Storage", role: .destructive) {
                            Task {
                                await controller.wipeStorage(for: activeAppId)
                            }
                        }
                    }
                }
            }

            Section("Reset") {
                Button("Wipe All Local Data", role: .destructive) {
                    confirmWipeAll = true
                }
                .accessibilityIdentifier("menu-wipe-all")
                .confirmationDialog(
                    "Remove all cached apps, SQLite data, and server credentials?",
                    isPresented: $confirmWipeAll,
                    titleVisibility: .visible
                ) {
                    Button("Wipe Everything", role: .destructive) {
                        Task {
                            await controller.wipeAllLocalData()
                        }
                    }
                }
            }
        }
        .navigationTitle("Smush")
    }
}

private struct SafeModeAppsListView: View {
    @ObservedObject var controller: SmushHostController

    var body: some View {
        List {
            Section {
                VStack(alignment: .leading, spacing: 4) {
                    Text("Safe Mode")
                        .font(.headline)
                        .foregroundStyle(.orange)
                        .accessibilityIdentifier("safe-mode-banner")
                    Text("JavaScript execution is disabled.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }

            Section("Installed Apps") {
                if controller.installedApps.isEmpty {
                    Text("No cached apps")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                } else {
                    ForEach(controller.installedApps) { summary in
                        VStack(alignment: .leading, spacing: 2) {
                            Text(summary.displayName)
                                .font(.headline)
                            Text("\(summary.appId) · gen \(summary.currentGeneration.map(String.init) ?? "-")")
                                .font(.caption2)
                                .foregroundStyle(.secondary)
                        }
                    }
                }
            }

            Section("Built-in Demos") {
                Text("hello (disabled in Safe Mode)")
                    .font(.caption)
                Text("counter (disabled in Safe Mode)")
                    .font(.caption)
            }

            Section {
                Button("Exit Safe Mode") {
                    controller.exitSafeMode()
                }
                .accessibilityIdentifier("exit-safe-mode-button")
            }
        }
        .accessibilityIdentifier("native-app-list")
        .navigationTitle("Safe Mode")
    }
}

private struct NativeAppsListView: View {
    @ObservedObject var controller: SmushHostController

    static func isLauncherFailure(_ status: String) -> Bool {
        status.hasPrefix("Failed to launch") || status.hasPrefix("No healthy release")
            || status.hasPrefix("Fixture seeding failed") || status.hasPrefix("Failed to load trust root")
    }

    var body: some View {
        List {
            if let keyErr = controller.deviceKeyError {
                Section("Identity Key Error") {
                    Text(keyErr)
                        .font(.caption)
                        .foregroundStyle(.red)
                        .accessibilityIdentifier("device-key-error-banner")
                }
            }

            if Self.isLauncherFailure(controller.syncStatus) {
                // A launch or seeding failure must be visible on the launcher itself, not only on the
                // trusted menu's status page (otherwise a tap that fails looks like a tap that did nothing).
                Section("Status") {
                    Text(controller.syncStatus)
                        .font(.caption2)
                        .foregroundStyle(.orange)
                        .accessibilityIdentifier("launcher-status")
                }
            }

            if !controller.installedApps.isEmpty {
                Section("Installed Apps") {
                    ForEach(controller.installedApps) { summary in
                        VStack(alignment: .leading, spacing: 2) {
                            Button {
                                Task {
                                    await controller.launchCachedApp(appId: summary.appId)
                                }
                            } label: {
                                HStack {
                                    Text(summary.displayName)
                                    if summary.isLauncher {
                                        Text("Launcher")
                                            .font(.caption2)
                                            .foregroundStyle(.secondary)
                                    }
                                    if controller.activeAppId == summary.appId {
                                        Spacer()
                                        Image(systemName: "checkmark.circle.fill")
                                            .foregroundStyle(.green)
                                    }
                                }
                                .frame(maxWidth: .infinity, alignment: .leading)
                            }
                            .accessibilityLabel(summary.displayName)
                            .accessibilityIdentifier("launcher-app-\(summary.appId)")
                            Text("\(summary.appId) · gen \(summary.currentGeneration.map(String.init) ?? "-")")
                                .font(.caption2)
                                .foregroundStyle(.secondary)
                            if let err = summary.lastFailure {
                                Text("Fallback note: \(err)")
                                    .font(.caption2)
                                    .foregroundStyle(.orange)
                                    .lineLimit(1)
                                    .accessibilityIdentifier("launcher-fallback-\(summary.appId)")
                            }
                        }
                    }
                }
            }

            Section("Demos") {
                Button("Hello Demo") {
                    controller.launchDemo(name: "hello")
                }
                .accessibilityIdentifier("launch-demo-hello")

                Button("Counter Demo") {
                    controller.launchDemo(name: "counter")
                }
                .accessibilityIdentifier("launch-demo-counter")
            }

            Section {
                Button("Pair Server") {
                    controller.activeSheet = .pairServer
                }
                Button(controller.isSyncing ? "Syncing..." : "Sync Now") {
                    controller.syncNow()
                }
                .disabled(controller.isSyncing)
                Button("Safe Mode") {
                    controller.enterSafeMode()
                }
            }
        }
        .accessibilityIdentifier("native-app-list")
        .navigationTitle("Apps")
    }
}

private struct PairingView: View {
    @ObservedObject var controller: SmushHostController
    #if os(iOS)
    @State private var showQRScanner = false
    #endif

    var body: some View {
        Form {
            if let keyErr = controller.deviceKeyError {
                Section("Identity Key Error") {
                    Text(keyErr)
                        .font(.caption)
                        .foregroundStyle(.red)
                        .accessibilityIdentifier("pair-key-error")
                }
            }

            #if os(iOS)
            if controller.profile == .phone {
                Section("QR Pairing") {
                    Button("Scan QR") {
                        showQRScanner = true
                    }
                    .disabled(controller.isPairing)
                    .accessibilityIdentifier("pair-scan-qr-button")

                    TextField("Paste pairing link", text: $controller.pairingLinkInput)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .onChange(of: controller.pairingLinkInput) { _, _ in
                            controller.pairingLinkError = nil
                        }
                        .onSubmit {
                            controller.applyPairingQR(controller.pairingLinkInput)
                        }
                        .accessibilityIdentifier("pair-link-input")

                    Button("Apply Pairing Link") {
                        controller.applyPairingQR(controller.pairingLinkInput)
                    }
                    .disabled(
                        controller.isPairing
                            || controller.pairingLinkInput.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                    )
                    .accessibilityIdentifier("pair-link-apply-button")

                    if let linkError = controller.pairingLinkError {
                        Text(linkError)
                            .font(.caption)
                            .foregroundStyle(.red)
                            .accessibilityIdentifier("pair-link-error")
                    }
                }
            }
            #endif

            Section("Server") {
                TextField("https://smush.local:8443", text: $controller.serverURLString)
                    #if os(iOS) || os(watchOS)
                    .textInputAutocapitalization(.never)
                    #endif
                    .autocorrectionDisabled()
                    .accessibilityIdentifier("pair-server-url")

                TextField("Server SPKI sha256 (optional)", text: $controller.expectedServerSPKIPin)
                    #if os(iOS) || os(watchOS)
                    .textInputAutocapitalization(.never)
                    #endif
                    .autocorrectionDisabled()
                    .accessibilityIdentifier("pair-expected-spki")

                if controller.isPairing {
                    Button("Cancel Pairing", role: .destructive) {
                        controller.cancelPairing()
                    }
                } else {
                    Button("Start Pairing") {
                        controller.startPairing()
                    }
                    .disabled(controller.deviceKey == nil)
                    .accessibilityIdentifier("pair-start-button")
                }
            }

            if let phrase = controller.pairingPhrase {
                Section("Verification Phrase") {
                    Text(phrase)
                        .font(.headline)
                        .accessibilityIdentifier("pair-word-phrase")
                    if let spki = controller.observedServerSPKIPin {
                        Text("Server Cert SPKI: \(spki)")
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                            .accessibilityIdentifier("pair-server-spki")
                    }
                    if let hint = controller.pairingHint {
                        Text(hint)
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                    }
                }
            } else if let spki = controller.observedServerSPKIPin {
                Section("Server Certificate") {
                    Text("Server Cert SPKI: \(spki)")
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                        .accessibilityIdentifier("pair-server-spki")
                }
            }

            Section("Device Key Fingerprint") {
                if let key = controller.deviceKey {
                    Text(key.formattedFingerprint)
                        .font(.caption)
                        .accessibilityIdentifier("pair-key-fingerprint")
                    Text(key.thumbprint)
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                } else {
                    Text(controller.deviceKeyError ?? "Persistent device identity key unavailable")
                        .font(.caption)
                        .foregroundStyle(.red)
                        .accessibilityIdentifier("pair-key-fingerprint-error")
                }
            }

            Section("Status") {
                Text(controller.pairingStatus)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                if let pairedURL = controller.pairedServerURL {
                    Text("Paired: \(pairedURL)")
                        .font(.caption2)
                        .foregroundStyle(.green)
                }
            }
        }
        .navigationTitle("Pair Server")
        #if os(iOS)
        .sheet(isPresented: $showQRScanner) {
            PairingQRScannerSheet(
                onCode: { code in
                    try controller.applyPairingQROrThrow(code)
                    showQRScanner = false
                },
                onCancel: {
                    showQRScanner = false
                }
            )
        }
        #endif
    }
}

@MainActor
private struct DiagnosticsView: View {
    @ObservedObject var controller: SmushHostController

    var body: some View {
        List {
            Section("Runtime") {
                LabeledContent("Profile", value: controller.profile.rawValue)
                LabeledContent("Safe Mode", value: controller.isSafeMode ? "Yes" : "No")
                LabeledContent("Active App", value: controller.activeAppId ?? "Launcher")
                LabeledContent("Instances", value: "\(controller.allInstances().count)")
                LabeledContent("Key Backing", value: controller.deviceKey?.storageKind.rawValue ?? "Unavailable")
                LabeledContent(
                    "Fingerprint",
                    value: controller.deviceKey?.formattedFingerprint ?? (controller.deviceKeyError ?? "Unavailable")
                )
                LabeledContent("Sync", value: controller.syncStatus)
                LabeledContent("Remote Debugging", value: controller.isRemoteDebuggingActive ? "On" : "Off")
            }

            if let active = controller.activeInstance {
                ActiveInstanceDiagnosticsSection(appInstance: active)
            }
        }
        .navigationTitle("Diagnostics")
    }
}

@MainActor
private struct ActiveInstanceDiagnosticsSection: View {
    @ObservedObject var appInstance: AppInstance

    var body: some View {
        Section("Active App") {
            LabeledContent("JS Heap", value: "\(appInstance.memoryUsedBytes) B")
            if let gen = appInstance.currentGeneration {
                LabeledContent("Generation", value: "\(gen)")
            }
            if let err = appInstance.lastError {
                Text("Last Error: \(err)")
                    .font(.caption)
                    .foregroundStyle(.red)
            }
        }

        Section("Logs") {
            if appInstance.logs.isEmpty {
                Text("No logs yet")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            } else {
                ForEach(appInstance.logs.suffix(20)) { entry in
                    Text("[\(entry.level)] \(entry.message)")
                        .font(.caption2)
                }
            }
        }
    }
}

private struct VersionView: View {
    private var appVersion: String {
        let short = Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? "0.1.0"
        let build = Bundle.main.infoDictionary?["CFBundleVersion"] as? String ?? "1"
        return "\(short) (\(build))"
    }

    var body: some View {
        List {
            LabeledContent("App", value: appVersion)
            LabeledContent("UI Protocol", value: "v1")
            LabeledContent("JS Engine", value: "QuickJS-NG v0.18.0")
            LabeledContent("Storage", value: "SQLite3")
        }
        .navigationTitle("Version")
    }
}

/// TEST-ONLY (UI tests, NATIVE-011): surfaces the outbox process-kill probe result; shown only when
/// the app is launched with `-SmushOutboxProbe` (DEBUG builds only).
#if DEBUG
@MainActor
private struct OutboxProbeView: View {
    let mode: String
    let count: Int

    private var text: String {
        mode.hasPrefix("error:") ? mode : "outbox-pending: \(count)"
    }

    var body: some View {
        VStack(spacing: 8) {
            Text(text)
                .font(.headline)
                .accessibilityIdentifier("outbox-probe")
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .navigationTitle("Outbox Probe")
    }
}
#endif

private struct RemoteDebuggingBannerView: View {
    var body: some View {
        HStack(spacing: 6) {
            Image(systemName: "ant.fill")
                .font(.caption2)
            Text("Remote debugging on")
                .font(.caption.weight(.semibold))
        }
        .foregroundStyle(.white)
        .frame(maxWidth: .infinity)
        .padding(.vertical, 4)
        .padding(.horizontal, 8)
        .background(Color.orange)
        .accessibilityIdentifier("remote-debugging-banner")
    }
}
