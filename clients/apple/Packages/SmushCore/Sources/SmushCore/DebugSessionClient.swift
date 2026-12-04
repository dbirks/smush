import Combine
import CoreGraphics
import Foundation
import ImageIO
import SwiftUI

// MARK: - Per-server Remote Debugging Persistence

public protocol RemoteDebuggingStore: Sendable {
    func isEnabled(forServerKey serverKey: String) -> Bool
    func setEnabled(_ enabled: Bool, forServerKey serverKey: String)
    func clearAll()
}

public final class UserDefaultsRemoteDebuggingStore: RemoteDebuggingStore, @unchecked Sendable {
    private static let keyPrefix = "smush.remoteDebugging."
    private let lock = NSLock()
    private let defaults: UserDefaults

    public init(suiteName: String? = nil) {
        if let suiteName, let suite = UserDefaults(suiteName: suiteName) {
            self.defaults = suite
        } else {
            self.defaults = .standard
        }
    }

    public func isEnabled(forServerKey serverKey: String) -> Bool {
        let key = Self.storageKey(for: serverKey)
        lock.lock()
        defer { lock.unlock() }
        return defaults.bool(forKey: key)
    }

    public func setEnabled(_ enabled: Bool, forServerKey serverKey: String) {
        let key = Self.storageKey(for: serverKey)
        lock.lock()
        defer { lock.unlock() }
        if enabled {
            defaults.set(true, forKey: key)
        } else {
            defaults.removeObject(forKey: key)
        }
    }

    public func clearAll() {
        lock.lock()
        defer { lock.unlock() }
        for key in defaults.dictionaryRepresentation().keys where key.hasPrefix(Self.keyPrefix) {
            defaults.removeObject(forKey: key)
        }
    }

    private static func storageKey(for serverKey: String) -> String {
        keyPrefix + Data(serverKey.utf8).sha256Hex()
    }
}

public final class InMemoryRemoteDebuggingStore: RemoteDebuggingStore, @unchecked Sendable {
    private let lock = NSLock()
    private var flags: [String: Bool] = [:]

    public init() {}

    public func isEnabled(forServerKey serverKey: String) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        return flags[serverKey] ?? false
    }

    public func setEnabled(_ enabled: Bool, forServerKey serverKey: String) {
        lock.lock()
        defer { lock.unlock() }
        flags[serverKey] = enabled
    }

    public func clearAll() {
        lock.lock()
        defer { lock.unlock() }
        flags.removeAll()
    }
}

// MARK: - App-Owned Screenshot Renderer

@MainActor
public enum AppScreenshotRenderer {
    nonisolated public static let maxPNGBytes = 1_572_864 // 1.5 MiB
    nonisolated public static let maxEnvelopeSafePNGBytes = 1_450_000 // leaves headroom for base64 + JSON wrapper under 2 MiB

    public struct RenderedScreenshot: Sendable, Equatable {
        public let pngData: Data
        public let width: Int
        public let height: Int

        public init(pngData: Data, width: Int, height: Int) {
            self.pngData = pngData
            self.width = width
            self.height = height
        }
    }

    public static func viewportSize(for profile: TreeProfile) -> CGSize {
        switch profile {
        case .watch:
            return CGSize(width: 198, height: 242)
        case .phone:
            return CGSize(width: 390, height: 844)
        }
    }

    public static func render(
        tree: UiTree,
        assetsBaseURL: URL?,
        profile: TreeProfile,
        maxBytes: Int = AppScreenshotRenderer.maxEnvelopeSafePNGBytes
    ) throws -> RenderedScreenshot {
        let viewport = viewportSize(for: profile)
        let appRootView = UiTreeView(tree: tree, assetsBaseURL: assetsBaseURL) { _ in }
            .frame(width: viewport.width, height: viewport.height, alignment: .topLeading)
            .environment(\.smushIsStaticSnapshotRender, true)

        let renderer = ImageRenderer(content: appRootView)
        renderer.proposedSize = ProposedViewSize(width: viewport.width, height: viewport.height)
        renderer.scale = 2.0

        guard let cgImage = renderer.cgImage else {
            throw SmushError(
                code: .UNAVAILABLE,
                message: "Unable to render app root view screenshot"
            )
        }

        let effectiveLimit = max(1, min(maxBytes, maxPNGBytes))
        return try encodeAndEnsureUnderLimit(cgImage: cgImage, maxBytes: effectiveLimit)
    }

    public static func encodeAndEnsureUnderLimit(
        cgImage: CGImage,
        maxBytes: Int = AppScreenshotRenderer.maxEnvelopeSafePNGBytes
    ) throws -> RenderedScreenshot {
        let limit = max(1, min(maxBytes, maxPNGBytes))
        var currentImage = cgImage
        guard var pngData = encodePNG(cgImage: currentImage) else {
            throw SmushError(code: .INTERNAL, message: "Failed to encode screenshot as PNG")
        }

        var attempts = 0
        while pngData.count > limit,
              (currentImage.width > 32 || currentImage.height > 32),
              attempts < 12 {
            attempts += 1
            guard let scaled = downscaleCGImage(currentImage, factor: 0.7),
                  let scaledData = encodePNG(cgImage: scaled) else {
                break
            }
            currentImage = scaled
            pngData = scaledData
        }

        guard pngData.count <= limit else {
            throw SmushError(
                code: .QUOTA,
                message: "Screenshot PNG size (\(pngData.count) B) exceeds \(limit) B limit"
            )
        }

        return RenderedScreenshot(
            pngData: pngData,
            width: currentImage.width,
            height: currentImage.height
        )
    }

    static func encodePNG(cgImage: CGImage) -> Data? {
        let mutableData = NSMutableData()
        guard let dest = CGImageDestinationCreateWithData(
            mutableData,
            "public.png" as CFString,
            1,
            nil
        ) else {
            return nil
        }
        CGImageDestinationAddImage(dest, cgImage, nil)
        guard CGImageDestinationFinalize(dest) else {
            return nil
        }
        return mutableData as Data
    }

    private static func downscaleCGImage(_ image: CGImage, factor: CGFloat) -> CGImage? {
        let newWidth = max(1, Int((CGFloat(image.width) * factor).rounded(.down)))
        let newHeight = max(1, Int((CGFloat(image.height) * factor).rounded(.down)))
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        guard let ctx = CGContext(
            data: nil,
            width: newWidth,
            height: newHeight,
            bitsPerComponent: 8,
            bytesPerRow: 0,
            space: colorSpace,
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
        ) else {
            return nil
        }
        ctx.interpolationQuality = .medium
        ctx.draw(image, in: CGRect(x: 0, y: 0, width: newWidth, height: newHeight))
        return ctx.makeImage()
    }
}

// MARK: - Debug Target & Snapshot Types

@MainActor
public struct DebugTargetState {
    public let isSafeMode: Bool
    public let profile: TreeProfile
    public let appId: String?
    public let instance: AppInstance?

    public init(
        isSafeMode: Bool,
        profile: TreeProfile,
        appId: String?,
        instance: AppInstance?
    ) {
        self.isSafeMode = isSafeMode
        self.profile = profile
        self.appId = appId
        self.instance = instance
    }
}

public struct DebugSnapshotElement: Codable, Sendable, Equatable {
    public let ref: String
    public let nodeId: String
    public let type: String
    public let role: String
    public let label: String
    public let text: String?
    public let value: JSONValue?
    public let state: String?
    public let testId: String?

    public init(
        ref: String,
        nodeId: String,
        type: String,
        role: String,
        label: String,
        text: String? = nil,
        value: JSONValue? = nil,
        state: String? = nil,
        testId: String? = nil
    ) {
        self.ref = ref
        self.nodeId = nodeId
        self.type = type
        self.role = role
        self.label = label
        self.text = text
        self.value = value
        self.state = state
        self.testId = testId
    }
}

public struct DebugSnapshotResult: Codable, Sendable, Equatable {
    public let appId: String?
    public let instanceId: String
    public let revision: Int
    public let elements: [DebugSnapshotElement]

    public init(
        appId: String?,
        instanceId: String,
        revision: Int,
        elements: [DebugSnapshotElement]
    ) {
        self.appId = appId
        self.instanceId = instanceId
        self.revision = revision
        self.elements = elements
    }
}

// MARK: - DebugSessionClient

private final class TaskCancelBag: @unchecked Sendable {
    private let lock = NSLock()
    private var task: Task<Void, Never>?

    func replace(with newTask: Task<Void, Never>?) {
        lock.lock()
        let old = task
        task = newTask
        lock.unlock()
        old?.cancel()
    }

    func cancel() {
        replace(with: nil)
    }
}

@MainActor
public final class DebugSessionClient: ObservableObject {
    public struct Configuration: Sendable, Equatable {
        public let pollWaitSeconds: Int
        public let idleDelays: [Duration]
        public let errorDelays: [Duration]

        public static let `default` = Configuration(
            pollWaitSeconds: 10,
            idleDelays: [.milliseconds(250), .milliseconds(500), .seconds(1), .seconds(2), .seconds(5)],
            errorDelays: [.seconds(1), .seconds(2), .seconds(4), .seconds(8), .seconds(15)]
        )

        public init(
            pollWaitSeconds: Int = 10,
            idleDelays: [Duration] = [.milliseconds(250), .milliseconds(500), .seconds(1), .seconds(2), .seconds(5)],
            errorDelays: [Duration] = [.seconds(1), .seconds(2), .seconds(4), .seconds(8), .seconds(15)]
        ) {
            self.pollWaitSeconds = min(max(pollWaitSeconds, 0), 25)
            self.idleDelays = idleDelays
            self.errorDelays = errorDelays
        }
    }

    public static let allowlistedCommands: Set<String> = [
        "snapshot", "tap", "input", "scroll", "wait", "screenshot", "inspect", "logs"
    ]
    public static let maxWaitTimeoutMs = 10_000
    public static let defaultWaitTimeoutMs = 3_000
    private static let maxInputTextBytes = 4_096

    @Published public private(set) var isEnabled: Bool = false
    @Published public private(set) var isPolling: Bool = false
    /// True after `closeForBackground()` ended the session (AC-23). The session must not be
    /// restored silently: it stays refused until an explicit start or a changed pairing.
    @Published public private(set) var isClosedForBackground: Bool = false
    @Published public private(set) var lastError: String?
    @Published public private(set) var lastCommandAt: Date?

    private let apiClient: APIClient
    private let serverStore: ServerStore
    private let tokenCoordinator: TokenRefreshCoordinator
    private let deviceKey: DeviceKey?
    private let configuration: Configuration
    private var targetProvider: @MainActor () -> DebugTargetState
    private let eventDispatcher: @MainActor (AppInstance, UiEvent) -> Void
    private let screenshotProvider: @MainActor (UiTree, URL?, TreeProfile) throws -> AppScreenshotRenderer.RenderedScreenshot
    private let pollTaskBag = TaskCancelBag()
    private var pollGeneration = 0

    // Active snapshot state, bound strictly to a single active AppInstance + tree revision.
    private var activeRefs: [String: UiNode] = [:]
    private var snapshotAppId: String?
    private var snapshotInstanceObjectId: ObjectIdentifier?
    private var snapshotInstanceId: String?
    private var snapshotRevision: Int?
    private var refCounter: Int = 1
    private var closedForBackgroundServerKey: String?
    /// Server key of the pairing the polling loop last saw; used to latch a background close.
    private var lastPairedServerKey: String?

    public init(
        apiClient: APIClient,
        serverStore: ServerStore,
        tokenCoordinator: TokenRefreshCoordinator = TokenRefreshCoordinator(),
        deviceKey: DeviceKey?,
        configuration: Configuration = .default,
        targetProvider: @escaping @MainActor () -> DebugTargetState = {
            DebugTargetState(isSafeMode: true, profile: .watch, appId: nil, instance: nil)
        },
        eventDispatcher: @escaping @MainActor (AppInstance, UiEvent) -> Void = { instance, event in
            instance.dispatch(event)
        },
        screenshotProvider: @escaping @MainActor (UiTree, URL?, TreeProfile) throws -> AppScreenshotRenderer.RenderedScreenshot = { tree, assetsBaseURL, profile in
            try AppScreenshotRenderer.render(tree: tree, assetsBaseURL: assetsBaseURL, profile: profile)
        }
    ) {
        self.apiClient = apiClient
        self.serverStore = serverStore
        self.tokenCoordinator = tokenCoordinator
        self.deviceKey = deviceKey
        self.configuration = configuration
        self.targetProvider = targetProvider
        self.eventDispatcher = eventDispatcher
        self.screenshotProvider = screenshotProvider
    }

    deinit {
        pollTaskBag.cancel()
    }

    public func setTargetProvider(_ provider: @escaping @MainActor () -> DebugTargetState) {
        self.targetProvider = provider
    }

    public static func serverKey(for session: ServerSession) -> String {
        if let serverId = session.serverId?.trimmingCharacters(in: .whitespacesAndNewlines),
           !serverId.isEmpty {
            return "serverId:\(serverId)"
        }
        if let url = URL(string: session.serverURL),
           let comps = URLComponents(url: url, resolvingAgainstBaseURL: false),
           let scheme = comps.scheme?.lowercased(),
           let host = comps.host?.lowercased(),
           !host.isEmpty {
            let port = comps.port ?? 443
            return "origin:\(scheme)://\(host):\(port)"
        }
        return "url:\(session.serverURL)"
    }

    public func setEnabled(_ enabled: Bool) {
        if enabled {
            _ = startSession(explicit: false)
        } else {
            closeSession()
        }
    }

    /// Ends the active debug session because the host app left the foreground (AC-23). Synchronous
    /// on purpose: the host calls it straight from the `scenePhase` transition, before the OS may
    /// suspend the process.
    ///
    /// The long poll is cancelled, command results stop being accepted, snapshot refs are
    /// invalidated, and the session is latched closed: it is not restored silently by a later
    /// foreground preference restore. It reopens only via an explicit start
    /// (`startSession(explicit: true)`, i.e. the user toggle) or after the device pairs with a
    /// different server (`resumeAfterForeground()`). The latched state is in-memory only, so a new
    /// app launch may restore a saved preference as a brand-new session.
    public func closeForBackground() {
        isClosedForBackground = true
        // Key of the pairing the session ran on (as observed by the last poll), so a later silent
        // restore can tell "same session resumed" from "new pairing". Nil when nothing was ever
        // paired/polled: then only an explicit start reopens.
        closedForBackgroundServerKey = lastPairedServerKey
        closeSession()
    }

    /// Opens a debug session for the currently paired server.
    ///
    /// - Parameter explicit: `true` for a user-initiated start (the remote debugging toggle or an
    ///   explicit new preview/debug session); it always supersedes a prior background close.
    ///   `false` is the silent preference-restore path (`setEnabled(true)`): it is refused while a
    ///   background close is latched.
    /// - Returns: false when the open attempt was refused or suppressed by Safe Mode.
    @discardableResult
    public func startSession(explicit: Bool) -> Bool {
        let target = targetProvider()
        guard !target.isSafeMode else {
            closeSession()
            return false
        }
        if isClosedForBackground {
            guard explicit else {
                lastError = Self.backgroundClosedMessage
                return false
            }
            closedForBackgroundServerKey = nil
            isClosedForBackground = false
        }
        if isEnabled && isPolling {
            return true
        }
        pollGeneration += 1
        let generation = pollGeneration
        isEnabled = true
        isPolling = true
        lastError = nil
        let task = Task<Void, Never> { [weak self] in
            guard let self else { return }
            await self.runPollingLoop(generation: generation)
        }
        pollTaskBag.replace(with: task)
        return true
    }

    /// Called by the host when the app returns to the foreground: reopens the session only when it
    /// was never closed for background, or when the device paired with a different server since
    /// (AC-23 — a backgrounded session must not resume silently).
    @discardableResult
    public func resumeAfterForeground() async -> Bool {
        guard isClosedForBackground else {
            return startSession(explicit: false)
        }
        guard let closedKey = closedForBackgroundServerKey else {
            lastError = Self.backgroundClosedMessage
            return false
        }
        guard let session = try? await serverStore.load(), session.isPaired else {
            return false
        }
        let serverKey = Self.serverKey(for: session)
        guard serverKey != closedKey else {
            lastError = Self.backgroundClosedMessage
            return false
        }
        closedForBackgroundServerKey = nil
        isClosedForBackground = false
        return startSession(explicit: false)
    }

    private func closeSession() {
        pollGeneration += 1
        isEnabled = false
        isPolling = false
        pollTaskBag.cancel()
        invalidateRefs()
    }

    private static let backgroundClosedMessage =
        "Debug session closed for background; start a new session to resume remote debugging"

    public func invalidateRefs() {
        activeRefs.removeAll()
        snapshotAppId = nil
        snapshotInstanceObjectId = nil
        snapshotInstanceId = nil
        snapshotRevision = nil
    }

    public static func clampWaitTimeoutMs(_ rawValue: Double?) throws -> Int {
        guard let rawValue else {
            return defaultWaitTimeoutMs
        }
        guard rawValue.isFinite, rawValue >= 0 else {
            throw SmushError(code: .INVALID_ARGUMENT, message: "Invalid wait timeoutMs")
        }
        let clamped = min(max(rawValue, 10), Double(maxWaitTimeoutMs))
        return Int(clamped.rounded())
    }

    public func execute(command: DebugCommandEnvelope) async -> DebugCommandResultPayload {
        guard !isClosedForBackground else {
            return .failure(
                commandId: command.id,
                error: SmushError(
                    code: .UNAVAILABLE,
                    message: "Debug session closed for background",
                    retryable: false
                )
            )
        }
        guard Self.allowlistedCommands.contains(command.kind) else {
            return .failure(
                commandId: command.id,
                error: SmushError(
                    code: .INVALID_ARGUMENT,
                    message: "Unsupported debug command '\(command.kind)'",
                    retryable: false
                )
            )
        }

        switch command.kind {
        case "snapshot":
            return handleSnapshot(command: command)
        case "tap":
            return handleTap(command: command)
        case "input":
            return handleInput(command: command)
        case "scroll":
            return handleScroll(command: command)
        case "wait":
            return await handleWait(command: command)
        case "screenshot":
            return handleScreenshot(command: command)
        case "inspect":
            return handleInspect(command: command)
        case "logs":
            return handleLogs(command: command)
        default:
            return .failure(
                commandId: command.id,
                error: SmushError(
                    code: .INVALID_ARGUMENT,
                    message: "Unsupported debug command '\(command.kind)'",
                    retryable: false
                )
            )
        }
    }

    // MARK: - Polling Loop

    private func isCurrentPoll(_ generation: Int) -> Bool {
        generation == pollGeneration && !Task.isCancelled && isEnabled
    }

    private func runPollingLoop(generation: Int) async {
        var idleAttempt = 0
        var errorAttempt = 0

        while isCurrentPoll(generation) {
            let target = targetProvider()
            if target.isSafeMode {
                isPolling = false
                return
            }
            guard let deviceKey else {
                lastError = "Persistent device identity key is unavailable"
                isPolling = false
                return
            }
            let loadedSession = try? await serverStore.load()
            guard isCurrentPoll(generation) else { return }
            guard let session = loadedSession, session.isPaired else {
                lastError = "Not paired with a server"
                isPolling = false
                return
            }
            lastPairedServerKey = Self.serverKey(for: session)
            // AC-23: never keep polling for a session that was closed on background.
            if isClosedForBackground {
                lastError = Self.backgroundClosedMessage
                closeSession()
                return
            }

            do {
                let maybeCommand = try await tokenCoordinator.executeWithRefresh(
                    apiClient: apiClient,
                    serverStore: serverStore,
                    key: deviceKey
                ) { [self, apiClient, deviceKey, pollWaitSeconds = configuration.pollWaitSeconds] baseURL, accessToken in
                    guard await self.isCurrentPoll(generation) else { throw CancellationError() }
                    try Task.checkCancellation()
                    return try await apiClient.fetchNextDebugCommand(
                        baseURL: baseURL,
                        key: deviceKey,
                        accessToken: accessToken,
                        waitSeconds: pollWaitSeconds
                    )
                }

                guard isCurrentPoll(generation) else { return }

                if let command = maybeCommand {
                    idleAttempt = 0
                    errorAttempt = 0
                    lastError = nil

                    guard isCurrentPoll(generation) && !isClosedForBackground else { return }
                    lastCommandAt = Date()

                    let payload = await execute(command: command)
                    guard isCurrentPoll(generation) && !isClosedForBackground else { return }

                    await postResult(payload, sessionId: command.sessionId, commandId: command.id, deviceKey: deviceKey, generation: generation)
                    guard isCurrentPoll(generation) else { return }
                } else {
                    errorAttempt = 0
                    lastError = nil
                    let delay = Self.backoffDelay(from: configuration.idleDelays, attempt: idleAttempt)
                    idleAttempt += 1
                    if delay > .zero {
                        try? await Task.sleep(for: delay)
                    }
                }
            } catch is CancellationError {
                break
            } catch let err as APIClientError where err.isUnauthenticated {
                guard isCurrentPoll(generation) else { return }
                lastError = err.localizedDescription
                isPolling = false
                return
            } catch {
                guard isCurrentPoll(generation) else { return }
                lastError = error.localizedDescription
                let delay = Self.backoffDelay(from: configuration.errorDelays, attempt: errorAttempt)
                errorAttempt += 1
                if delay > .zero {
                    try? await Task.sleep(for: delay)
                }
            }
        }
        guard isCurrentPoll(generation) else { return }
        isPolling = false
    }

    private func postResult(
        _ payload: DebugCommandResultPayload,
        sessionId: String,
        commandId: String,
        deviceKey: DeviceKey,
        generation: Int
    ) async {
        do {
            _ = try await tokenCoordinator.executeWithRefresh(
                apiClient: apiClient,
                serverStore: serverStore,
                key: deviceKey
            ) { [self, apiClient, deviceKey] baseURL, accessToken in
                guard await self.isCurrentPoll(generation) else { throw CancellationError() }
                try Task.checkCancellation()
                return try await apiClient.postDebugCommandResult(
                    baseURL: baseURL,
                    key: deviceKey,
                    accessToken: accessToken,
                    sessionId: sessionId,
                    payload: payload
                )
            }
        } catch let err as APIClientError where err.isUnauthenticated {
            guard isCurrentPoll(generation) else { return }
            lastError = err.localizedDescription
            isPolling = false
            pollTaskBag.cancel()
        } catch let err as APIClientError {
            guard isCurrentPoll(generation) else { return }
            if case .httpError(let statusCode, let problem) = err, statusCode == 413 {
                let fallback = DebugCommandResultPayload.failure(
                    commandId: commandId,
                    error: problem ?? SmushError(code: .QUOTA, message: "Debug result exceeds 2 MiB limit", retryable: false)
                )
                _ = try? await tokenCoordinator.executeWithRefresh(
                    apiClient: apiClient,
                    serverStore: serverStore,
                    key: deviceKey
                ) { [self, apiClient, deviceKey] baseURL, accessToken in
                    guard await self.isCurrentPoll(generation) else { throw CancellationError() }
                    try Task.checkCancellation()
                    return try await apiClient.postDebugCommandResult(
                        baseURL: baseURL,
                        key: deviceKey,
                        accessToken: accessToken,
                        sessionId: sessionId,
                        payload: fallback
                    )
                }
            } else {
                lastError = err.localizedDescription
            }
        } catch {
            guard isCurrentPoll(generation) else { return }
            lastError = error.localizedDescription
        }
    }

    private static func backoffDelay(from schedule: [Duration], attempt: Int) -> Duration {
        guard !schedule.isEmpty else { return .zero }
        let idx = min(max(attempt, 0), schedule.count - 1)
        return schedule[idx]
    }

    // MARK: - Current App Resolution & Isolation

    private func currentTargetApp(command: DebugCommandEnvelope) -> Result<(appId: String?, instance: AppInstance, tree: UiTree, target: DebugTargetState), SmushError> {
        let target = targetProvider()
        guard !target.isSafeMode else {
            return .failure(SmushError(code: .UNAVAILABLE, message: "Remote debugging is disabled in Safe Mode"))
        }
        guard let instance = target.instance else {
            return .failure(SmushError(code: .UNAVAILABLE, message: "No active app instance"))
        }
        let resolvedAppId = target.appId ?? instance.currentAppId
        if let expectedAppId = command.appId ?? command.args["appId"]?.stringValue,
           let resolvedAppId,
           expectedAppId != resolvedAppId {
            return .failure(SmushError(code: .DENIED, message: "Cross-app debug access denied"))
        }
        guard let tree = instance.tree else {
            return .failure(SmushError(code: .UNAVAILABLE, message: "No UI tree committed yet", retryable: true))
        }
        if let expectedInstanceId = command.args["instanceId"]?.stringValue,
           expectedInstanceId != tree.instanceId {
            return .failure(SmushError(code: .STALE_REVISION, message: "Cross-app or stale instanceId"))
        }
        return .success((resolvedAppId, instance, tree, target))
    }

    private func resolveRef(command: DebugCommandEnvelope) -> Result<(node: UiNode, instance: AppInstance, tree: UiTree), SmushError> {
        guard let ref = command.args["ref"]?.stringValue, !ref.isEmpty else {
            return .failure(SmushError(code: .INVALID_ARGUMENT, message: "ref is required"))
        }
        switch currentTargetApp(command: command) {
        case .failure(let err):
            return .failure(err)
        case .success(let ctx):
            guard snapshotAppId == ctx.appId,
                  snapshotInstanceObjectId == ObjectIdentifier(ctx.instance),
                  snapshotInstanceId == ctx.tree.instanceId,
                  snapshotRevision == ctx.tree.revision,
                  let node = activeRefs[ref] else {
                return .failure(
                    SmushError(
                        code: .STALE_REVISION,
                        message: "ref is stale or belongs to another app; take a new snapshot",
                        retryable: false
                    )
                )
            }
            return .success((node, ctx.instance, ctx.tree))
        }
    }

    // MARK: - Command Handlers

    private func handleSnapshot(command: DebugCommandEnvelope) -> DebugCommandResultPayload {
        switch currentTargetApp(command: command) {
        case .failure(let err):
            return .failure(commandId: command.id, error: err)
        case .success(let ctx):
            activeRefs.removeAll()
            snapshotAppId = ctx.appId
            snapshotInstanceObjectId = ObjectIdentifier(ctx.instance)
            snapshotInstanceId = ctx.tree.instanceId
            snapshotRevision = ctx.tree.revision

            var elements: [DebugSnapshotElement] = []
            func visit(_ node: UiNode) {
                if node.props["hidden"]?.boolValue == true {
                    return
                }
                if node.type == KnownUiNodeType.Modal.rawValue && node.props["open"]?.boolValue != true {
                    return
                }
                let ref = "e\(refCounter)"
                refCounter += 1
                activeRefs[ref] = node

                elements.append(
                    DebugSnapshotElement(
                        ref: ref,
                        nodeId: node.id,
                        type: node.type,
                        role: Self.inferRole(node),
                        label: Self.inferLabel(node),
                        text: node.props["text"]?.stringValue,
                        value: Self.inferValue(node),
                        state: Self.inferState(node),
                        testId: node.props["testId"]?.stringValue
                    )
                )

                for child in node.children {
                    visit(child)
                }
            }

            visit(ctx.tree.root)
            let snapshot = DebugSnapshotResult(
                appId: ctx.appId,
                instanceId: ctx.tree.instanceId,
                revision: ctx.tree.revision,
                elements: elements
            )
            guard let jsonValue = Self.encodeToJSONValue(snapshot) else {
                return .failure(
                    commandId: command.id,
                    error: SmushError(code: .INTERNAL, message: "Failed to encode snapshot")
                )
            }
            return .success(commandId: command.id, result: jsonValue)
        }
    }

    private func handleInspect(command: DebugCommandEnvelope) -> DebugCommandResultPayload {
        switch resolveRef(command: command) {
        case .failure(let err):
            return .failure(commandId: command.id, error: err)
        case .success(let resolved):
            let node = resolved.node
            var resultObj: [String: JSONValue] = [
                "id": .string(node.id),
                "nodeId": .string(node.id),
                "type": .string(node.type),
                "role": .string(Self.inferRole(node)),
                "label": .string(Self.inferLabel(node)),
                "props": .object(node.props),
                "childCount": .number(Double(node.children.count))
            ]
            if let text = node.props["text"]?.stringValue {
                resultObj["text"] = .string(text)
            }
            if let testId = node.props["testId"]?.stringValue {
                resultObj["testId"] = .string(testId)
            }
            return .success(commandId: command.id, result: .object(resultObj))
        }
    }

    private func handleTap(command: DebugCommandEnvelope) -> DebugCommandResultPayload {
        switch resolveRef(command: command) {
        case .failure(let err):
            return .failure(commandId: command.id, error: err)
        case .success(let resolved):
            let node = resolved.node
            let tree = resolved.tree
            if node.props["disabled"]?.boolValue == true {
                return .failure(
                    commandId: command.id,
                    error: SmushError(code: .DENIED, message: "Element is disabled")
                )
            }

            if node.type == KnownUiNodeType.Toggle.rawValue {
                guard let handlerId = node.props["onToggle"]?.stringValue else {
                    return .failure(
                        commandId: command.id,
                        error: SmushError(code: .UNAVAILABLE, message: "Toggle has no onToggle handler")
                    )
                }
                let nextVal = !(node.props["value"]?.boolValue ?? false)
                eventDispatcher(
                    resolved.instance,
                    UiEvent(
                        instanceId: tree.instanceId,
                        revision: tree.revision,
                        nodeId: node.id,
                        eventType: .toggle,
                        handlerId: handlerId,
                        payload: UiEventPayload(value: .bool(nextVal))
                    )
                )
                return .success(
                    commandId: command.id,
                    result: .object([
                        "tapped": .bool(true),
                        "nodeId": .string(node.id),
                        "value": .bool(nextVal)
                    ])
                )
            }

            guard let handlerId = node.props["onPress"]?.stringValue else {
                return .failure(
                    commandId: command.id,
                    error: SmushError(
                        code: .UNAVAILABLE,
                        message: "Node '\(node.type)' has no press handler"
                    )
                )
            }

            eventDispatcher(
                resolved.instance,
                UiEvent(
                    instanceId: tree.instanceId,
                    revision: tree.revision,
                    nodeId: node.id,
                    eventType: .press,
                    handlerId: handlerId
                )
            )
            return .success(
                commandId: command.id,
                result: .object([
                    "tapped": .bool(true),
                    "nodeId": .string(node.id)
                ])
            )
        }
    }

    private func handleInput(command: DebugCommandEnvelope) -> DebugCommandResultPayload {
        switch resolveRef(command: command) {
        case .failure(let err):
            return .failure(commandId: command.id, error: err)
        case .success(let resolved):
            let node = resolved.node
            let tree = resolved.tree
            guard let text = command.args["text"]?.stringValue,
                  text.utf8.count <= Self.maxInputTextBytes else {
                return .failure(
                    commandId: command.id,
                    error: SmushError(code: .INVALID_ARGUMENT, message: "text string is required (max 4096 bytes)")
                )
            }

            switch node.type {
            case KnownUiNodeType.TextInput.rawValue:
                let clamped: String
                if let maxLength = node.props["maxLength"]?.intValue, maxLength >= 0, text.count > maxLength {
                    clamped = String(text.prefix(maxLength))
                } else {
                    clamped = text
                }
                if let onChange = node.props["onChange"]?.stringValue {
                    eventDispatcher(
                        resolved.instance,
                        UiEvent(
                            instanceId: tree.instanceId,
                            revision: tree.revision,
                            nodeId: node.id,
                            eventType: .change,
                            handlerId: onChange,
                            payload: UiEventPayload(value: .string(clamped))
                        )
                    )
                }
                if command.args["submit"]?.boolValue == true,
                   let onSubmit = node.props["onSubmit"]?.stringValue {
                    eventDispatcher(
                        resolved.instance,
                        UiEvent(
                            instanceId: tree.instanceId,
                            revision: tree.revision,
                            nodeId: node.id,
                            eventType: .submit,
                            handlerId: onSubmit,
                            payload: UiEventPayload(value: .string(clamped))
                        )
                    )
                }
                return .success(
                    commandId: command.id,
                    result: .object(["updated": .bool(true), "nodeId": .string(node.id)])
                )

            case KnownUiNodeType.Picker.rawValue:
                guard let onChange = node.props["onChange"]?.stringValue else {
                    return .failure(
                        commandId: command.id,
                        error: SmushError(code: .UNAVAILABLE, message: "Picker has no onChange handler")
                    )
                }
                eventDispatcher(
                    resolved.instance,
                    UiEvent(
                        instanceId: tree.instanceId,
                        revision: tree.revision,
                        nodeId: node.id,
                        eventType: .change,
                        handlerId: onChange,
                        payload: UiEventPayload(value: .string(text))
                    )
                )
                return .success(
                    commandId: command.id,
                    result: .object(["updated": .bool(true), "nodeId": .string(node.id)])
                )

            case KnownUiNodeType.Slider.rawValue:
                guard let num = Double(text), num.isFinite else {
                    return .failure(
                        commandId: command.id,
                        error: SmushError(code: .INVALID_ARGUMENT, message: "Slider input must be a finite number")
                    )
                }
                guard let onChange = node.props["onChange"]?.stringValue else {
                    return .failure(
                        commandId: command.id,
                        error: SmushError(code: .UNAVAILABLE, message: "Slider has no onChange handler")
                    )
                }
                let minVal = node.props["min"]?.doubleValue ?? 0
                let rawMax = node.props["max"]?.doubleValue ?? 1
                let maxVal = rawMax > minVal ? rawMax : minVal + 1
                let clamped = min(max(num, minVal), maxVal)
                eventDispatcher(
                    resolved.instance,
                    UiEvent(
                        instanceId: tree.instanceId,
                        revision: tree.revision,
                        nodeId: node.id,
                        eventType: .change,
                        handlerId: onChange,
                        payload: UiEventPayload(value: .number(clamped))
                    )
                )
                return .success(
                    commandId: command.id,
                    result: .object(["updated": .bool(true), "nodeId": .string(node.id)])
                )

            default:
                return .failure(
                    commandId: command.id,
                    error: SmushError(
                        code: .INVALID_ARGUMENT,
                        message: "Node '\(node.type)' does not accept input"
                    )
                )
            }
        }
    }

    private func handleScroll(command: DebugCommandEnvelope) -> DebugCommandResultPayload {
        switch resolveRef(command: command) {
        case .failure(let err):
            return .failure(commandId: command.id, error: err)
        case .success(let resolved):
            let node = resolved.node
            let tree = resolved.tree
            guard let direction = command.args["direction"]?.stringValue,
                  ["up", "down", "left", "right"].contains(direction) else {
                return .failure(
                    commandId: command.id,
                    error: SmushError(code: .INVALID_ARGUMENT, message: "direction must be up|down|left|right")
                )
            }

            if direction == "down",
               node.type == KnownUiNodeType.List.rawValue,
               let onEndReached = node.props["onEndReached"]?.stringValue {
                eventDispatcher(
                    resolved.instance,
                    UiEvent(
                        instanceId: tree.instanceId,
                        revision: tree.revision,
                        nodeId: node.id,
                        eventType: .endReached,
                        handlerId: onEndReached
                    )
                )
            }

            return .success(
                commandId: command.id,
                result: .object([
                    "scrolled": .bool(true),
                    "nodeId": .string(node.id),
                    "direction": .string(direction)
                ])
            )
        }
    }

    private func handleWait(command: DebugCommandEnvelope) async -> DebugCommandResultPayload {
        let text = command.args["text"]?.stringValue
        let testId = command.args["testId"]?.stringValue
        let hasText = text.map { !$0.isEmpty } ?? false
        let hasTestId = testId.map { !$0.isEmpty } ?? false
        guard hasText || hasTestId else {
            return .failure(
                commandId: command.id,
                error: SmushError(code: .INVALID_ARGUMENT, message: "wait requires text or testId")
            )
        }

        let timeoutMs: Int
        do {
            timeoutMs = try Self.clampWaitTimeoutMs(command.args["timeoutMs"]?.doubleValue)
        } catch let err as SmushError {
            return .failure(commandId: command.id, error: err)
        } catch {
            return .failure(
                commandId: command.id,
                error: SmushError(code: .INVALID_ARGUMENT, message: error.localizedDescription)
            )
        }

        if let expectedAppId = command.appId ?? command.args["appId"]?.stringValue,
           let activeAppId = targetProvider().appId ?? targetProvider().instance?.currentAppId,
           expectedAppId != activeAppId {
            return .failure(
                commandId: command.id,
                error: SmushError(code: .DENIED, message: "Cross-app debug access denied")
            )
        }

        let deadline = Date().addingTimeInterval(Double(timeoutMs) / 1000.0)
        while !Task.isCancelled {
            let target = targetProvider()
            if target.isSafeMode {
                return .failure(
                    commandId: command.id,
                    error: SmushError(code: .UNAVAILABLE, message: "Remote debugging is disabled in Safe Mode")
                )
            }
            if let tree = target.instance?.tree, Self.treeMatches(tree.root, text: text, testId: testId) {
                return .success(commandId: command.id, result: .object(["found": .bool(true)]))
            }
            if Date() >= deadline {
                break
            }
            try? await Task.sleep(for: .milliseconds(25))
        }

        let targetDesc = hasTestId ? "testId='\(testId ?? "")'" : "text='\(text ?? "")'"
        return .failure(
            commandId: command.id,
            error: SmushError(
                code: .TIMEOUT,
                message: "Timed out waiting for \(targetDesc)",
                retryable: true
            )
        )
    }

    private func handleLogs(command: DebugCommandEnvelope) -> DebugCommandResultPayload {
        let target = targetProvider()
        guard !target.isSafeMode else {
            return .failure(
                commandId: command.id,
                error: SmushError(code: .UNAVAILABLE, message: "Remote debugging is disabled in Safe Mode")
            )
        }
        guard let instance = target.instance else {
            return .failure(
                commandId: command.id,
                error: SmushError(code: .UNAVAILABLE, message: "No active app instance")
            )
        }
        let resolvedAppId = target.appId ?? instance.currentAppId
        if let expectedAppId = command.appId ?? command.args["appId"]?.stringValue,
           let resolvedAppId,
           expectedAppId != resolvedAppId {
            return .failure(
                commandId: command.id,
                error: SmushError(code: .DENIED, message: "Cross-app debug access denied")
            )
        }

        let rawLimit = command.args["limit"]?.intValue ?? 200
        let limit = min(max(rawLimit, 0), 200)
        let scopedLogs = instance.logs.filter { entry in
            guard let resolvedAppId else { return true }
            return entry.appId == resolvedAppId
        }
        let sliced = limit == 0 ? [] : Array(scopedLogs.suffix(limit))
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]

        let encodedEntries: [JSONValue] = sliced.map { entry in
            .object([
                "timestamp": .string(formatter.string(from: entry.timestamp)),
                "level": .string(entry.level),
                "message": .string(entry.message)
            ])
        }
        return .success(commandId: command.id, result: .object(["logs": .array(encodedEntries)]))
    }

    private func handleScreenshot(command: DebugCommandEnvelope) -> DebugCommandResultPayload {
        switch currentTargetApp(command: command) {
        case .failure(let err):
            return .failure(commandId: command.id, error: err)
        case .success(let ctx):
            do {
                let rendered = try screenshotProvider(ctx.tree, ctx.instance.assetsBaseURL, ctx.target.profile)
                guard rendered.pngData.count <= AppScreenshotRenderer.maxPNGBytes else {
                    return .failure(
                        commandId: command.id,
                        error: SmushError(
                            code: .QUOTA,
                            message: "Screenshot exceeds 1.5 MiB limit"
                        )
                    )
                }
                return .success(
                    commandId: command.id,
                    result: .object([
                        "png": .string(rendered.pngData.base64EncodedString()),
                        "mimeType": .string("image/png"),
                        "bytes": .number(Double(rendered.pngData.count)),
                        "width": .number(Double(rendered.width)),
                        "height": .number(Double(rendered.height))
                    ])
                )
            } catch let err as SmushError {
                return .failure(commandId: command.id, error: err)
            } catch {
                return .failure(
                    commandId: command.id,
                    error: SmushError(code: .INTERNAL, message: error.localizedDescription)
                )
            }
        }
    }

    // MARK: - Semantic Tree Helpers

    private static func treeMatches(_ node: UiNode, text: String?, testId: String?) -> Bool {
        if node.props["hidden"]?.boolValue == true {
            return false
        }
        if node.type == KnownUiNodeType.Modal.rawValue && node.props["open"]?.boolValue != true {
            return false
        }
        if let testId, !testId.isEmpty, node.props["testId"]?.stringValue == testId {
            return true
        }
        if let text, !text.isEmpty {
            let label = inferLabel(node)
            if label.contains(text) {
                return true
            }
        }
        return node.children.contains { treeMatches($0, text: text, testId: testId) }
    }

    private static func inferRole(_ node: UiNode) -> String {
        switch node.type {
        case KnownUiNodeType.Button.rawValue, KnownUiNodeType.NavigationLink.rawValue:
            return "button"
        case KnownUiNodeType.TextInput.rawValue:
            return "textbox"
        case KnownUiNodeType.Toggle.rawValue:
            return "switch"
        case KnownUiNodeType.Picker.rawValue:
            return "combobox"
        case KnownUiNodeType.Slider.rawValue:
            return "slider"
        case KnownUiNodeType.Progress.rawValue:
            return "progressbar"
        case KnownUiNodeType.List.rawValue:
            return "list"
        case KnownUiNodeType.Modal.rawValue:
            return "dialog"
        case KnownUiNodeType.Image.rawValue, KnownUiNodeType.Icon.rawValue:
            return "image"
        case KnownUiNodeType.Text.rawValue:
            return "text"
        default:
            return node.type.lowercased()
        }
    }

    private static func inferLabel(_ node: UiNode) -> String {
        if let v = node.props["accessibilityLabel"]?.stringValue { return v }
        if let v = node.props["label"]?.stringValue { return v }
        if let v = node.props["text"]?.stringValue { return v }
        if let v = node.props["title"]?.stringValue { return v }
        if let v = node.props["placeholder"]?.stringValue { return v }
        if let v = node.props["name"]?.stringValue { return v }
        if let v = node.props["asset"]?.stringValue { return v }
        return ""
    }

    private static func inferValue(_ node: UiNode) -> JSONValue? {
        guard let v = node.props["value"] else { return nil }
        switch v {
        case .string, .number, .bool:
            return v
        default:
            return nil
        }
    }

    private static func inferState(_ node: UiNode) -> String? {
        if node.props["hidden"]?.boolValue == true { return "hidden" }
        if node.props["disabled"]?.boolValue == true { return "disabled" }
        if node.type == KnownUiNodeType.Modal.rawValue {
            return node.props["open"]?.boolValue == true ? "open" : "closed"
        }
        return nil
    }

    private static func encodeToJSONValue<T: Encodable>(_ value: T) -> JSONValue? {
        guard let data = try? JSONEncoder().encode(value) else { return nil }
        return try? JSONDecoder().decode(JSONValue.self, from: data)
    }
}
