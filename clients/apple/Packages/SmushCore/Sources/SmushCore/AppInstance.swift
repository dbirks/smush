import Combine
import Foundation

@MainActor
public final class AppInstance: ObservableObject {
    public enum State: Sendable, Equatable {
        case idle
        case loading
        case running
        case failed(String)
        case stopped
    }

    @Published public private(set) var tree: UiTree?
    @Published public private(set) var state: State = .idle
    @Published public private(set) var logs: [CapabilityBroker.LogEntry] = []
    @Published public private(set) var lastError: String?
    @Published public private(set) var memoryUsedBytes: Int = 0
    @Published public private(set) var firstCommitAt: Date?
    @Published public private(set) var assetsBaseURL: URL?

    public let broker: CapabilityBroker
    private var engine: Engine?
    private var currentContext: CapabilityBroker.AppContext?
    private var currentProfile: TreeProfile = .watch
    private var runId = UUID()
    private var startupTask: Task<Void, Never>?
    private var lifecycleTask: Task<Void, Never>?
    private var onFirstHealthyCommit: (@MainActor @Sendable () -> Void)?
    private var onFatalError: (@MainActor @Sendable (String) -> Void)?
    private let maxLogEntries = 200

    public var currentAppId: String? { currentContext?.appId }
    public var currentGeneration: Int? { currentContext?.generation }
    public var currentGrantedCapabilities: Set<String> { currentContext?.grantedCapabilities ?? [] }

    public init(broker: CapabilityBroker = CapabilityBroker()) {
        self.broker = broker
    }

    public func updateGrantedCapabilities(_ capabilities: Set<String>) {
        guard let existing = currentContext else { return }
        currentContext = CapabilityBroker.AppContext(
            appId: existing.appId,
            deviceId: existing.deviceId,
            generation: existing.generation,
            platform: existing.platform,
            screenClass: existing.screenClass,
            grantedCapabilities: capabilities,
            serverId: existing.serverId,
            appUuid: existing.appUuid
        )
    }

    public func updatePairing(serverId: String?, deviceId: String?, appUuid: String? = nil) {
        guard let existing = currentContext else { return }
        currentContext = CapabilityBroker.AppContext(
            appId: existing.appId,
            deviceId: deviceId ?? existing.deviceId,
            generation: existing.generation,
            platform: existing.platform,
            screenClass: existing.screenClass,
            grantedCapabilities: existing.grantedCapabilities,
            serverId: serverId ?? existing.serverId,
            appUuid: appUuid ?? existing.appUuid
        )
    }

    public func load(
        bundleSource: String,
        filename: String = "bundle.js",
        context: CapabilityBroker.AppContext,
        profile: TreeProfile,
        assetsBaseURL: URL? = nil,
        limits: EngineLimits? = nil,
        onFirstHealthyCommit: (@MainActor @Sendable () -> Void)? = nil,
        onFatalError: (@MainActor @Sendable (String) -> Void)? = nil
    ) {
        stop()

        let activeRunId = UUID()
        self.runId = activeRunId
        self.currentContext = context
        self.currentProfile = profile
        self.assetsBaseURL = assetsBaseURL
        self.tree = nil
        self.lastError = nil
        self.firstCommitAt = nil
        self.state = .loading
        self.onFirstHealthyCommit = onFirstHealthyCommit
        self.onFatalError = onFatalError

        let effectiveLimits = limits ?? EngineLimits.defaults(for: profile)

        do {
            let createdEngine = try Engine(limits: effectiveLimits) { [weak self] json in
                Task { @MainActor [weak self] in
                    guard let self, self.runId == activeRunId else { return }
                    self.handleGuestMessage(json, runId: activeRunId)
                }
            }
            self.engine = createdEngine
            let useStartupSlice = (limits == nil)
            if useStartupSlice {
                createdEngine.setSliceMs(2000)
            }

            self.startupTask = Task { [weak self] in
                do {
                    try await createdEngine.eval(source: bundleSource, filename: filename)
                    try await createdEngine.start()
                    if useStartupSlice {
                        createdEngine.setSliceMs(0)
                    }
                    await MainActor.run {
                        guard let self, self.runId == activeRunId else { return }
                        self.memoryUsedBytes = createdEngine.memoryUsed()
                    }
                } catch {
                    if useStartupSlice {
                        createdEngine.setSliceMs(0)
                    }
                    await MainActor.run {
                        guard let self, self.runId == activeRunId else { return }
                        let message = error.localizedDescription
                        self.recordFailure(message)
                    }
                }
            }
        } catch {
            recordFailure(error.localizedDescription)
        }
    }

    private var eventDeliveryTail: Task<Void, Never>?

    public func dispatch(_ event: UiEvent) {
        guard let engine else { return }
        let activeRunId = runId
        do {
            let json = try HostMessage.encodeUiEvent(event)
            // Events must reach the guest in dispatch order (e.g. change before submit, rapid taps),
            // so each delivery waits for the previous one instead of racing as an independent Task.
            let previous = eventDeliveryTail
            eventDeliveryTail = Task { [weak self] in
                await previous?.value
                do {
                    try await engine.deliver(json: json)
                    await MainActor.run {
                        guard let self, self.runId == activeRunId else { return }
                        self.memoryUsedBytes = engine.memoryUsed()
                    }
                } catch {
                    await MainActor.run {
                        guard let self, self.runId == activeRunId else { return }
                        self.recordFailure(error.localizedDescription)
                    }
                }
            }
        } catch {
            recordFailure("Failed to encode UI event: \(error.localizedDescription)")
        }
    }

    public func sendLifecycle(_ phase: LifecyclePhase) {
        guard let engine else { return }
        guard let json = try? HostMessage.encodeLifecycle(phase) else { return }
        let activeRunId = runId
        let pendingStartup = startupTask
        let previousLifecycle = lifecycleTask
        lifecycleTask = Task { @MainActor [weak self] in
            if let pendingStartup {
                await pendingStartup.value
            }
            if let previousLifecycle {
                await previousLifecycle.value
            }
            guard let self, self.runId == activeRunId, self.engine === engine else { return }
            try? await engine.deliver(json: json)
        }
    }

    public func stop() {
        runId = UUID()
        startupTask?.cancel()
        startupTask = nil
        lifecycleTask?.cancel()
        lifecycleTask = nil
        if let engine {
            if let stopJSON = try? HostMessage.encodeLifecycle(.stop) {
                try? engine.deliverSync(json: stopJSON)
            }
            engine.dispose()
        }
        engine = nil
        currentContext = nil
        assetsBaseURL = nil
        onFirstHealthyCommit = nil
        onFatalError = nil
        if case .idle = state {
            return
        }
        state = .stopped
    }

    private func handleGuestMessage(_ json: String, runId activeRunId: UUID) {
        guard self.runId == activeRunId else { return }
        do {
            let msg = try GuestMessage.decode(from: json)
            switch msg {
            case .uiCommit(let committedTree):
                try TreeValidator.validate(
                    committedTree,
                    profile: currentProfile,
                    rawByteCount: json.utf8.count
                )
                self.tree = committedTree
                self.state = .running
                if self.firstCommitAt == nil {
                    self.firstCommitAt = Date()
                    self.onFirstHealthyCommit?()
                    self.onFirstHealthyCommit = nil
                }
                if let engine {
                    self.memoryUsedBytes = engine.memoryUsed()
                }

            case .bridgeRequest(let request):
                guard let context = currentContext, let engine else { return }
                let broker = self.broker
                Task { [weak self] in
                    let response = await broker.handle(request, context: context)
                    guard let encoded = try? HostMessage.encodeBridgeResponse(response) else { return }
                    try? await engine.deliver(json: encoded)
                    await MainActor.run {
                        guard let self, self.runId == activeRunId else { return }
                        self.memoryUsedBytes = engine.memoryUsed()
                    }
                }

            case .log(let level, let message):
                let appId = currentContext?.appId ?? "unknown"
                // `console.*` text is guest-authored, so it is redacted like the broker's `log.*`
                // handler before it reaches this ring (log.json's "sanitized", audit F-1/F-5).
                appendLog(appId: appId, level: level, message: LogSanitizer.sanitize(message))

            case .ready(let entryKind):
                let appId = currentContext?.appId ?? "unknown"
                appendLog(appId: appId, level: "info", message: "guest ready (\(entryKind))")

            case .fatal(let message, let stack):
                // Guest-authored text (the runtime forwards the thrown message and the stack), so
                // `recordFailure` sanitizes it before the ring, the shell UI and the debug `logs`
                // command see it (log.json "sanitized", audit F-1/F-5 follow-up).
                let detail = stack.map { "\(message)\n\($0)" } ?? message
                recordFailure(detail)
            }
        } catch {
            // The validation message interpolates guest fields; sanitize before every sink (R30-005).
            let msg = LogSanitizer.sanitize("Protocol/validation error: \(error.localizedDescription)")
            appendLog(appId: currentContext?.appId ?? "unknown", level: "error", message: msg)
            if tree == nil {
                recordFailure(msg)
            } else {
                lastError = msg
            }
        }
    }

    /// Appends one entry to this instance's log ring. Every writer goes through here, so the text is
    /// clamped to the `log.json` message cap (`LogRing.append` on Android, which clamps to a tighter
    /// host budget). Guest-authored `console.*` lines arrive redacted from the call site above and
    /// failure text arrives redacted from `recordFailure`; host-side lines (`guest ready`, validation
    /// errors) keep their own text.
    private func appendLog(appId: String, level: String, message: String) {
        let text = LogSanitizer.truncateUtf8(message, maxBytes: LogSanitizer.maxMessageBytes)
        logs.append(CapabilityBroker.LogEntry(appId: appId, level: level, message: text))
        if logs.count > maxLogEntries {
            logs.removeFirst(logs.count - maxLogEntries)
        }
    }

    /// The single funnel for failure text. A fatal detail is guest-authored (thrown message plus
    /// stack), and an engine error can quote guest script text, so the whole run is redacted once
    /// here — the ring, `lastError`, `state` and the `onFatalError` shell callback all see the same
    /// sanitized string and no unsanitized copy is retained (Android: `recordFailureLog` in
    /// `MainActivity`).
    private func recordFailure(_ message: String) {
        let detail = LogSanitizer.sanitize(message)
        lastError = detail
        state = .failed(detail)
        appendLog(appId: currentContext?.appId ?? "unknown", level: "error", message: detail)
        onFatalError?(detail)
        onFatalError = nil
    }
}
