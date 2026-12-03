import Combine
import Foundation
import SwiftUI

public struct LaunchOptions: Sendable, Equatable {
    public let safeMode: Bool
    public let demoName: String?

    public init(safeMode: Bool, demoName: String?) {
        self.safeMode = safeMode
        self.demoName = demoName
    }

    public static func fromEnvironment(
        arguments: [String] = CommandLine.arguments,
        defaults: UserDefaults = .standard
    ) -> LaunchOptions {
        var safeMode = defaults.bool(forKey: "SmushSafeMode")
        var demoName = defaults.string(forKey: "SmushDemo")

        for idx in arguments.indices {
            let arg = arguments[idx]
            if arg == "-SmushSafeMode", idx + 1 < arguments.count {
                let val = arguments[idx + 1].uppercased()
                safeMode = (val == "YES" || val == "TRUE" || val == "1")
            } else if arg == "-SmushDemo", idx + 1 < arguments.count {
                demoName = arguments[idx + 1]
            }
        }
        return LaunchOptions(safeMode: safeMode, demoName: demoName)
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

@MainActor
public final class SmushHostController: ObservableObject {
    @Published public var isSafeMode: Bool = false
    @Published public var activeAppId: String?
    @Published public private(set) var activeInstance: AppInstance?
    @Published public var activeSheet: HostSheet?
    @Published public var cachedApps: [String] = []
    @Published public var installedApps: [ReleaseCache.CachedAppSummary] = []
    @Published public var syncStatus: String = "Not synced"
    @Published public var isSyncing: Bool = false
    @Published public var lastSyncAt: Date?

    // Pairing state
    @Published public var serverURLString: String = "https://smush.local:8443"
    @Published public var pairingPhrase: String?
    @Published public var pairingHint: String?
    @Published public var pairingStatus: String = "Enter your Smush server URL to pair."
    @Published public var isPairing: Bool = false
    @Published public var pairedServerURL: String?

    public let profile: TreeProfile
    public let broker: CapabilityBroker
    public let releaseCache: ReleaseCache
    public let serverStore: ServerStore
    public let apiClient: APIClient
    public let deviceKey: DeviceKey
    public let tokenCoordinator: TokenRefreshCoordinator
    public let syncService: SyncService

    private var instances: [String: AppInstance] = [:]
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
        bootTimeout: Duration = ReleaseCache.defaultBootTimeout
    ) {
        let resolvedBroker = broker ?? CapabilityBroker(profile: profile)
        let resolvedKey = deviceKey ?? (try? DeviceKey.loadOrCreate()) ?? DeviceKey.ephemeralForTesting()
        let coordinator = TokenRefreshCoordinator()

        self.profile = profile
        self.broker = resolvedBroker
        self.releaseCache = releaseCache
        self.serverStore = serverStore
        self.apiClient = apiClient
        self.deviceKey = resolvedKey
        self.tokenCoordinator = coordinator
        self.syncService = SyncService(
            apiClient: apiClient,
            serverStore: serverStore,
            releaseCache: releaseCache,
            deviceKey: resolvedKey,
            tokenCoordinator: coordinator,
            profile: profile,
            bootTimeout: bootTimeout
        )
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

    public func bootstrapIfNeeded(bundle: Bundle = .main) {
        guard !didBootstrap else { return }
        didBootstrap = true

        let options = LaunchOptions.fromEnvironment()
        if options.safeMode {
            enterSafeMode()
            return
        }

        Task {
            await refreshCachedApps()
            if let session = await serverStore.load() {
                self.pairedServerURL = session.serverURL
                self.serverURLString = session.serverURL
            }
            if let demo = options.demoName {
                self.launchDemo(name: demo, from: bundle)
            } else if let launcher = self.installedApps.first(where: \.isLauncher) ?? self.installedApps.first {
                await self.launchCachedApp(appId: launcher.appId)
            }
        }
    }

    public func handleScenePhase(_ phase: ScenePhase) {
        switch phase {
        case .active:
            activeInstance?.sendLifecycle(.resume)
            guard !isSafeMode, LaunchOptions.fromEnvironment().demoName == nil else { return }
            Task {
                guard let session = await serverStore.load(), session.isPaired else { return }
                if let lastSyncAt, Date().timeIntervalSince(lastSyncAt) < 5 {
                    return
                }
                await performSync()
            }
        case .inactive, .background:
            activeInstance?.sendLifecycle(.suspend)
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
        for instance in instances.values {
            instance.stop()
        }
        activeAppId = nil
        activeInstance = nil
        isSafeMode = true
        activeSheet = nil
        Task {
            await refreshCachedApps()
        }
    }

    public func exitSafeMode() {
        isSafeMode = false
    }

    public func returnToLauncher() {
        activeInstance?.sendLifecycle(.suspend)
        activeAppId = nil
        activeInstance = nil
        activeSheet = nil
    }

    public func refreshCachedApps() async {
        cachedApps = await releaseCache.listCachedApps()
        installedApps = await releaseCache.listAppSummaries()
    }

    public func launchDemo(name: String, from bundle: Bundle = .main) {
        guard !isSafeMode else { return }
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let url = bundle.url(forResource: trimmed, withExtension: "js")
            ?? bundle.url(forResource: trimmed, withExtension: "js", subdirectory: "Resources"),
              let data = try? Data(contentsOf: url) else {
            syncStatus = "Missing demo bundle '\(trimmed).js'"
            return
        }
        let source = String(decoding: data, as: UTF8.self)
        let appId = "dev.smush.demo.\(trimmed)"
        if let prevId = activeAppId, prevId != appId {
            instances[prevId]?.sendLifecycle(.suspend)
        }
        let targetInstance = instance(for: appId)
        activeAppId = appId
        activeInstance = targetInstance
        activeSheet = nil

        let context = CapabilityBroker.AppContext(
            appId: appId,
            deviceId: "demo-device",
            generation: 1,
            grantedCapabilities: ["storage.local", "storage", "haptics", "log", "device"]
        )
        targetInstance.load(
            bundleSource: source,
            filename: "\(trimmed).js",
            context: context,
            profile: profile
        )
    }

    public func launchCachedApp(appId: String) async {
        guard !isSafeMode else { return }
        if let prevId = activeAppId, prevId != appId {
            instances[prevId]?.sendLifecycle(.suspend)
        }
        let targetInstance = instance(for: appId)
        activeAppId = appId
        activeInstance = targetInstance
        activeSheet = nil

        if case .running = targetInstance.state,
           targetInstance.currentAppId == appId,
           targetInstance.tree != nil {
            let latestGen = (try? await releaseCache.state(for: appId))?.currentGeneration
            if latestGen == targetInstance.currentGeneration {
                targetInstance.sendLifecycle(.resume)
                return
            }
        }

        let deviceId = (await serverStore.load())?.deviceId ?? "local-device"
        do {
            let report = try await releaseCache.bootWithWatchdogReport(
                appId: appId,
                into: targetInstance,
                profile: profile,
                deviceId: deviceId
            )
            await refreshCachedApps()
            switch report.outcome {
            case .healthy:
                break
            case .rolledBack(let failedGen, let reason, let fallback):
                syncStatus = "Gen \(failedGen) failed (\(reason)); rolled back to gen \(fallback.manifest.generation)"
            case .failed(_, let reason):
                syncStatus = "Failed to launch \(appId): \(reason)"
            case .none:
                syncStatus = "No healthy release for \(appId)"
                activeAppId = nil
                activeInstance = nil
            }
        } catch {
            syncStatus = "Failed to launch \(appId): \(error.localizedDescription)"
            activeAppId = nil
            activeInstance = nil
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
        guard let baseURL = URL(string: serverURLString.trimmingCharacters(in: .whitespacesAndNewlines)),
              let scheme = baseURL.scheme?.lowercased(),
              scheme == "https" || scheme == "http",
              baseURL.host != nil else {
            pairingStatus = "Invalid server URL"
            return false
        }

        isPairing = true
        pairingPhrase = nil
        pairingHint = nil
        pairingStatus = "Contacting server..."

        let platform = profile == .watch ? "watchos" : "ios"
        let label = profile == .watch ? "Apple Watch" : "iPhone"

        do {
            let start = try await apiClient.startEnrollment(
                baseURL: baseURL,
                key: deviceKey,
                label: label,
                platform: platform
            )
            self.pairingPhrase = start.userPhrase
            self.pairingHint = start.verificationHint
            self.pairingStatus = "Approve phrase on server, polling..."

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
                        trustKeys: approved.trustRoot
                    )
                    await serverStore.save(session)
                    self.pairedServerURL = baseURL.absoluteString
                    self.pairingStatus = "Paired as \(approved.deviceId)"
                    self.isPairing = false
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

    @discardableResult
    public func performSync() async -> SyncReport? {
        guard !isSafeMode else {
            syncStatus = "Sync disabled in Safe Mode"
            return nil
        }
        guard !isSyncing else { return nil }
        isSyncing = true
        defer { isSyncing = false }

        guard let session = await serverStore.load(), session.isPaired else {
            syncStatus = "Not paired with a server"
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
                }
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
        if activeAppId == appId {
            activeAppId = nil
            activeInstance = nil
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
        for instance in instances.values {
            instance.stop()
        }
        instances.removeAll()
        activeAppId = nil
        activeInstance = nil
        pairedServerURL = nil
        pairingPhrase = nil
        pairingHint = nil
        lastSyncAt = nil

        try? await broker.wipeAllStorage()
        try? await releaseCache.wipeAll()
        await serverStore.wipeCredentials()
        await refreshCachedApps()
        syncStatus = "Wiped all local app data and credentials"
        pairingStatus = "Enter your Smush server URL to pair."
    }
}

@MainActor
public struct TrustedHostRootView: View {
    @ObservedObject public var controller: SmushHostController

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

    public var body: some View {
        NavigationStack {
            mainContent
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

    var body: some View {
        List {
            if !controller.installedApps.isEmpty {
                Section("Installed Apps") {
                    ForEach(controller.installedApps) { summary in
                        Button {
                            Task {
                                await controller.launchCachedApp(appId: summary.appId)
                            }
                        } label: {
                            VStack(alignment: .leading, spacing: 2) {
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
                                Text("\(summary.appId) · gen \(summary.currentGeneration.map(String.init) ?? "-")")
                                    .font(.caption2)
                                    .foregroundStyle(.secondary)
                                if let err = summary.lastFailure {
                                    Text("Fallback note: \(err)")
                                        .font(.caption2)
                                        .foregroundStyle(.orange)
                                        .lineLimit(1)
                                }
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

    var body: some View {
        Form {
            Section("Server") {
                TextField("https://smush.local:8443", text: $controller.serverURLString)
                    #if os(iOS) || os(watchOS)
                    .textInputAutocapitalization(.never)
                    #endif
                    .autocorrectionDisabled()
                    .accessibilityIdentifier("pair-server-url")

                if controller.isPairing {
                    Button("Cancel Pairing", role: .destructive) {
                        controller.cancelPairing()
                    }
                } else {
                    Button("Start Pairing") {
                        controller.startPairing()
                    }
                    .accessibilityIdentifier("pair-start-button")
                }
            }

            if let phrase = controller.pairingPhrase {
                Section("Verification Phrase") {
                    Text(phrase)
                        .font(.headline)
                        .accessibilityIdentifier("pair-word-phrase")
                    if let hint = controller.pairingHint {
                        Text(hint)
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                    }
                }
            }

            Section("Device Key Fingerprint") {
                Text(controller.deviceKey.formattedFingerprint)
                    .font(.caption)
                    .accessibilityIdentifier("pair-key-fingerprint")
                Text(controller.deviceKey.thumbprint)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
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
                LabeledContent("Key Backing", value: controller.deviceKey.storageKind.rawValue)
                LabeledContent("Fingerprint", value: controller.deviceKey.formattedFingerprint)
                LabeledContent("Sync", value: controller.syncStatus)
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
