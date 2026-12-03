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
    @Published public var activeSheet: HostSheet?
    @Published public var cachedApps: [String] = []
    @Published public var syncStatus: String = "Not synced"
    @Published public var isSyncing: Bool = false

    // Pairing state
    @Published public var serverURLString: String = "https://smush.local:8443"
    @Published public var pairingPhrase: String?
    @Published public var pairingStatus: String = "Enter your Smush server URL to pair."
    @Published public var isPairing: Bool = false
    @Published public var pairedServerURL: String?

    public let profile: TreeProfile
    public let appInstance: AppInstance
    public let releaseCache: ReleaseCache
    public let serverStore: ServerStore
    public let apiClient: APIClient
    public let deviceKey: DeviceKey

    private var pairingTask: Task<Void, Never>?
    private var didBootstrap = false

    public init(
        profile: TreeProfile,
        appInstance: AppInstance = AppInstance(),
        releaseCache: ReleaseCache = ReleaseCache(),
        serverStore: ServerStore = ServerStore(),
        apiClient: APIClient = APIClient(),
        deviceKey: DeviceKey? = nil
    ) {
        self.profile = profile
        self.appInstance = appInstance
        self.releaseCache = releaseCache
        self.serverStore = serverStore
        self.apiClient = apiClient
        self.deviceKey = deviceKey ?? (try? DeviceKey.loadOrCreate()) ?? DeviceKey.ephemeralForTesting()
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
            } else if let firstApp = self.cachedApps.first {
                await self.launchCachedApp(appId: firstApp)
            }
        }
    }

    public func enterSafeMode() {
        pairingTask?.cancel()
        pairingTask = nil
        isPairing = false
        appInstance.stop()
        activeAppId = nil
        isSafeMode = true
        activeSheet = nil
        Task {
            await refreshCachedApps()
        }
    }

    public func exitSafeMode() {
        isSafeMode = false
    }

    public func refreshCachedApps() async {
        cachedApps = await releaseCache.listCachedApps()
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
        activeAppId = appId
        activeSheet = nil
        let context = CapabilityBroker.AppContext(
            appId: appId,
            deviceId: "demo-device",
            generation: 1,
            grantedCapabilities: ["storage", "haptics", "log", "device"]
        )
        appInstance.load(
            bundleSource: source,
            filename: "\(trimmed).js",
            context: context,
            profile: profile
        )
    }

    public func launchCachedApp(appId: String) async {
        guard !isSafeMode else { return }
        activeAppId = appId
        activeSheet = nil
        do {
            let loaded = try await releaseCache.bootWithWatchdog(
                appId: appId,
                into: appInstance,
                profile: profile
            )
            if loaded == nil {
                syncStatus = "No healthy release for \(appId); entering safe view"
                activeAppId = nil
            }
        } catch {
            syncStatus = "Failed to launch \(appId): \(error.localizedDescription)"
            activeAppId = nil
        }
    }

    public func startPairing() {
        pairingTask?.cancel()
        guard let baseURL = URL(string: serverURLString.trimmingCharacters(in: .whitespacesAndNewlines)),
              let scheme = baseURL.scheme?.lowercased(),
              scheme == "https" || scheme == "http" else {
            pairingStatus = "Invalid server URL"
            return
        }

        isPairing = true
        pairingPhrase = nil
        pairingStatus = "Contacting server..."

        let platform = profile == .watch ? "watchos" : "ios"
        let label = profile == .watch ? "Apple Watch" : "iPhone"

        pairingTask = Task { [weak self] in
            guard let self else { return }
            do {
                let start = try await apiClient.startEnrollment(
                    baseURL: baseURL,
                    key: deviceKey,
                    label: label,
                    platform: platform
                )
                self.pairingPhrase = start.userPhrase
                self.pairingStatus = "Approve phrase on server, polling..."

                let pollInterval = max(2, start.pollIntervalSeconds)
                while !Task.isCancelled {
                    try await Task.sleep(for: .seconds(pollInterval))
                    let poll = try await apiClient.pollEnrollment(
                        baseURL: baseURL,
                        key: deviceKey,
                        deviceCode: start.deviceCode
                    )
                    switch poll.state {
                    case "approved", "redeemed":
                        let session = ServerSession(
                            serverURL: baseURL.absoluteString,
                            deviceId: poll.deviceId,
                            accessToken: poll.accessToken,
                            refreshToken: poll.refreshToken,
                            trustKeys: poll.trustKeys ?? []
                        )
                        await serverStore.save(session)
                        self.pairedServerURL = baseURL.absoluteString
                        self.pairingStatus = "Paired as \(poll.deviceId ?? "device")"
                        self.isPairing = false
                        return
                    case "denied":
                        self.pairingStatus = "Enrollment denied by administrator"
                        self.isPairing = false
                        return
                    case "expired":
                        self.pairingStatus = "Enrollment expired; try again"
                        self.isPairing = false
                        return
                    default:
                        self.pairingStatus = "Waiting for approval..."
                    }
                }
            } catch is CancellationError {
                self.isPairing = false
                self.pairingStatus = "Pairing cancelled"
            } catch {
                self.isPairing = false
                self.pairingStatus = "Pairing error: \(error.localizedDescription)"
            }
        }
    }

    public func cancelPairing() {
        pairingTask?.cancel()
        pairingTask = nil
        isPairing = false
    }

    public func syncNow() {
        Task {
            isSyncing = true
            defer { isSyncing = false }

            guard let session = await serverStore.load(),
                  let baseURL = URL(string: session.serverURL),
                  let accessToken = session.accessToken else {
                syncStatus = "Not paired with a server"
                return
            }

            do {
                let sync = try await apiClient.syncDevice(
                    baseURL: baseURL,
                    key: deviceKey,
                    accessToken: accessToken
                )
                let trustedKeys = try ReleaseVerifier.buildKeyMap(from: sync.trustKeys)
                let targetName = profile == .watch ? "watchos" : "ios"
                var ackStates: [DeviceAckAppState] = []

                for app in sync.apps {
                    guard let release = app.release else { continue }
                    let unverifiedManifestData = Data(release.manifest.utf8)
                    let unverifiedMeta = try? JSONDecoder().decode(ReleaseManifest.self, from: unverifiedManifestData)
                    var objects: [String: Data] = [:]
                    if let meta = unverifiedMeta {
                        objects[meta.entryObject] = try await apiClient.downloadObject(
                            baseURL: baseURL,
                            key: deviceKey,
                            accessToken: accessToken,
                            hash: meta.entryObject
                        )
                        for asset in meta.assets {
                            objects[asset.hash] = try await apiClient.downloadObject(
                                baseURL: baseURL,
                                key: deviceKey,
                                accessToken: accessToken,
                                hash: asset.hash
                            )
                        }
                    }

                    do {
                        let verified = try await releaseCache.stageAndActivate(
                            signedRelease: release,
                            objects: objects,
                            trustedKeys: trustedKeys,
                            expectedTarget: targetName
                        )
                        ackStates.append(DeviceAckAppState(
                            appId: app.appId,
                            activeGeneration: verified.generation,
                            deploymentSequence: app.deploymentSequence,
                            status: "staged"
                        ))
                    } catch {
                        ackStates.append(DeviceAckAppState(
                            appId: app.appId,
                            activeGeneration: nil,
                            deploymentSequence: app.deploymentSequence,
                            status: "failed",
                            error: error.localizedDescription
                        ))
                    }
                }

                try await apiClient.ackDevice(
                    baseURL: baseURL,
                    key: deviceKey,
                    accessToken: accessToken,
                    ack: DeviceAckRequest(apps: ackStates)
                )
                await refreshCachedApps()
                syncStatus = "Synced \(sync.apps.count) app(s)"
            } catch {
                syncStatus = "Sync failed: \(error.localizedDescription)"
            }
        }
    }
}

@MainActor
public struct TrustedHostRootView: View {
    @ObservedObject public var controller: SmushHostController
    @ObservedObject private var appInstance: AppInstance

    public init(controller: SmushHostController) {
        self.controller = controller
        self.appInstance = controller.appInstance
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
        } else if let tree = appInstance.tree {
            UiTreeView(tree: tree) { event in
                Task { @MainActor in
                    controller.appInstance.dispatch(event)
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

private struct TrustedMenuView: View {
    @ObservedObject var controller: SmushHostController

    var body: some View {
        List {
            Button("Apps List") {
                controller.activeSheet = .appsList
            }
            .accessibilityIdentifier("menu-apps-list")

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

            Button("Sync Now") {
                controller.syncNow()
            }
            .accessibilityIdentifier("menu-sync-now")

            Button("Diagnostics") {
                controller.activeSheet = .diagnostics
            }
            .accessibilityIdentifier("menu-diagnostics")

            Button("Version") {
                controller.activeSheet = .version
            }
            .accessibilityIdentifier("menu-version")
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
                if controller.cachedApps.isEmpty {
                    Text("No cached apps")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                } else {
                    ForEach(controller.cachedApps, id: \.self) { appId in
                        Text(appId)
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
            if !controller.cachedApps.isEmpty {
                Section("Cached Apps") {
                    ForEach(controller.cachedApps, id: \.self) { appId in
                        Button(appId) {
                            Task {
                                await controller.launchCachedApp(appId: appId)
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
                }
            }

            Section("Device Key Fingerprint") {
                Text(controller.deviceKey.thumbprint)
                    .font(.caption2)
                    .accessibilityIdentifier("pair-key-fingerprint")
            }

            Section("Status") {
                Text(controller.pairingStatus)
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
        .navigationTitle("Pair Server")
    }
}

@MainActor
private struct DiagnosticsView: View {
    @ObservedObject var controller: SmushHostController
    @ObservedObject private var appInstance: AppInstance

    init(controller: SmushHostController) {
        self.controller = controller
        self.appInstance = controller.appInstance
    }

    var body: some View {
        List {
            Section("Runtime") {
                LabeledContent("Profile", value: controller.profile.rawValue)
                LabeledContent("Safe Mode", value: controller.isSafeMode ? "Yes" : "No")
                LabeledContent("JS Heap", value: "\(appInstance.memoryUsedBytes) B")
                LabeledContent("Key Backing", value: controller.deviceKey.storageKind.rawValue)
                LabeledContent("Sync", value: controller.syncStatus)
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
        .navigationTitle("Diagnostics")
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
        }
        .navigationTitle("Version")
    }
}
