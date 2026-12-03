import CQuickJS
import Foundation

public struct EngineLimits: Sendable, Equatable {
    public var memoryBytes: Int
    public var stackBytes: Int
    public var sliceMs: UInt32
    public var maxPendingTimers: UInt32
    public var maxMessageBytes: Int

    public init(
        memoryBytes: Int,
        stackBytes: Int,
        sliceMs: UInt32,
        maxPendingTimers: UInt32,
        maxMessageBytes: Int
    ) {
        self.memoryBytes = memoryBytes
        self.stackBytes = stackBytes
        self.sliceMs = sliceMs
        self.maxPendingTimers = maxPendingTimers
        self.maxMessageBytes = maxMessageBytes
    }

    public static func defaults(for profile: TreeProfile) -> EngineLimits {
        let profileName = profile == .watch ? "watch" : "phone"
        let raw = profileName.withCString { smush_engine_default_limits($0) }
        return EngineLimits(
            memoryBytes: raw.memory_bytes,
            stackBytes: raw.stack_bytes,
            sliceMs: raw.slice_ms,
            maxPendingTimers: raw.max_pending_timers,
            maxMessageBytes: raw.max_message_bytes
        )
    }
}

public enum EngineError: Error, LocalizedError, Sendable, Equatable {
    case initializationFailed
    case disposed
    case exception(String)
    case interrupted(String)
    case outOfMemory(String)
    case messageTooLarge
    case invalidArgument(String)
    case quotaExceeded

    public var errorDescription: String? {
        switch self {
        case .initializationFailed:
            return "Failed to initialize QuickJS engine"
        case .disposed:
            return "JS engine has been disposed"
        case .exception(let msg):
            return "JS exception: \(msg)"
        case .interrupted(let msg):
            return "JS execution interrupted (slice timeout): \(msg)"
        case .outOfMemory(let msg):
            return "JS engine out of memory: \(msg)"
        case .messageTooLarge:
            return "Bridge message exceeds maximum allowed byte size"
        case .invalidArgument(let msg):
            return "Invalid engine argument: \(msg)"
        case .quotaExceeded:
            return "Pending timer quota exceeded"
        }
    }
}

/// Holds C callback state and timers exclusively accessed on `queue`.
private final class CallbackBox: @unchecked Sendable {
    let queue: DispatchQueue
    let onPost: @Sendable (String) -> Void
    let nowMs: @Sendable () -> Double
    var rawEngine: OpaquePointer?
    var timers: [UInt32: DispatchSourceTimer] = [:]
    var isDisposed = false

    init(
        queue: DispatchQueue,
        onPost: @escaping @Sendable (String) -> Void,
        nowMs: @escaping @Sendable () -> Double
    ) {
        self.queue = queue
        self.onPost = onPost
        self.nowMs = nowMs
    }

    func scheduleTimer(id: UInt32, delayMs: Double) {
        guard !isDisposed else { return }
        timers[id]?.cancel()
        let timer = DispatchSource.makeTimerSource(queue: queue)
        let clampedMs = Int(max(0, min(delayMs, Double(Int.max / 2))).rounded())
        timer.schedule(deadline: .now() + .milliseconds(clampedMs))
        timer.setEventHandler { [weak self] in
            guard let self else { return }
            self.timers.removeValue(forKey: id)
            guard !self.isDisposed, let raw = self.rawEngine else { return }
            let status = smush_engine_fire_timer(raw, id)
            if status == SMUSH_ERR_INTERRUPTED || status == SMUSH_ERR_OOM {
                let detail = smush_engine_last_error(raw).map { String(cString: $0) } ?? ""
                let error: EngineError = status == SMUSH_ERR_INTERRUPTED
                    ? .interrupted(detail) : .outOfMemory(detail)
                let payload: [String: String] = ["type": "fatal", "message": error.localizedDescription]
                if let data = try? JSONSerialization.data(withJSONObject: payload),
                   let json = String(data: data, encoding: .utf8) {
                    self.onPost(json)
                }
                self.disposeOnQueue()
            }
        }
        timers[id] = timer
        timer.resume()
    }

    func cancelTimer(id: UInt32) {
        if let timer = timers.removeValue(forKey: id) {
            timer.cancel()
        }
    }

    func disposeOnQueue() {
        guard !isDisposed else { return }
        isDisposed = true
        let activeTimers = Array(timers.values)
        timers.removeAll()
        for t in activeTimers {
            t.cancel()
        }
        if let raw = rawEngine {
            rawEngine = nil
            smush_engine_free(raw)
        }
    }
}

private func smushPostCallback(ctx: UnsafeMutableRawPointer?, json: UnsafePointer<CChar>?, len: Int) {
    guard let ctx, let json else { return }
    let box = Unmanaged<CallbackBox>.fromOpaque(ctx).takeUnretainedValue()
    let bytes = UnsafeRawPointer(json).assumingMemoryBound(to: UInt8.self)
    let buffer = UnsafeBufferPointer(start: bytes, count: max(0, len))
    let str = String(decoding: buffer, as: UTF8.self)
    box.onPost(str)
}

private func smushNowMsCallback(ctx: UnsafeMutableRawPointer?) -> Double {
    guard let ctx else { return Date().timeIntervalSince1970 * 1000.0 }
    let box = Unmanaged<CallbackBox>.fromOpaque(ctx).takeUnretainedValue()
    return box.nowMs()
}

private func smushScheduleTimerCallback(ctx: UnsafeMutableRawPointer?, timerId: UInt32, delayMs: Double) {
    guard let ctx else { return }
    let box = Unmanaged<CallbackBox>.fromOpaque(ctx).takeUnretainedValue()
    box.scheduleTimer(id: timerId, delayMs: delayMs)
}

private func smushCancelTimerCallback(ctx: UnsafeMutableRawPointer?, timerId: UInt32) {
    guard let ctx else { return }
    let box = Unmanaged<CallbackBox>.fromOpaque(ctx).takeUnretainedValue()
    box.cancelTimer(id: timerId)
}

/// Swift wrapper around `SmushEngine` enforcing single-serial-queue execution.
///
/// `@unchecked Sendable`: all C engine calls and timer mutations are strictly serialized
/// onto `queue`.
public final class Engine: @unchecked Sendable {
    private let queue: DispatchQueue
    private let box: CallbackBox

    public init(
        limits: EngineLimits = .defaults(for: .watch),
        nowMs: @escaping @Sendable () -> Double = { Date().timeIntervalSince1970 * 1000.0 },
        onPost: @escaping @Sendable (String) -> Void
    ) throws {
        let queue = DispatchQueue(label: "dev.smush.engine.\(UUID().uuidString)", qos: .userInitiated)
        let box = CallbackBox(queue: queue, onPost: onPost, nowMs: nowMs)
        self.queue = queue
        self.box = box

        var cLimits = SmushLimits(
            memory_bytes: limits.memoryBytes,
            stack_bytes: limits.stackBytes,
            slice_ms: limits.sliceMs,
            max_pending_timers: limits.maxPendingTimers,
            max_message_bytes: limits.maxMessageBytes
        )
        var callbacks = SmushHostCallbacks(
            post: smushPostCallback,
            now_ms: smushNowMsCallback,
            schedule_timer: smushScheduleTimerCallback,
            cancel_timer: smushCancelTimerCallback
        )

        let created: Bool = queue.sync {
            let ctxPtr = Unmanaged.passUnretained(box).toOpaque()
            guard let enginePtr = smush_engine_new(&cLimits, &callbacks, ctxPtr) else {
                return false
            }
            box.rawEngine = enginePtr
            return true
        }

        if !created {
            throw EngineError.initializationFailed
        }
    }

    deinit {
        let boxToDispose = self.box
        queue.async {
            boxToDispose.disposeOnQueue()
        }
    }

    public func eval(source: String, filename: String = "bundle.js") async throws {
        try await withCheckedThrowingContinuation { continuation in
            queue.async {
                do {
                    try self.evalSyncOnQueue(source: source, filename: filename)
                    continuation.resume()
                } catch {
                    continuation.resume(throwing: error)
                }
            }
        }
    }

    public func evalSync(source: String, filename: String = "bundle.js") throws {
        try queue.sync {
            try evalSyncOnQueue(source: source, filename: filename)
        }
    }

    public func start() async throws {
        try await withCheckedThrowingContinuation { continuation in
            queue.async {
                do {
                    try self.startSyncOnQueue()
                    continuation.resume()
                } catch {
                    continuation.resume(throwing: error)
                }
            }
        }
    }

    public func startSync() throws {
        try queue.sync {
            try startSyncOnQueue()
        }
    }

    public func deliver(json: String) async throws {
        try await withCheckedThrowingContinuation { continuation in
            queue.async {
                do {
                    try self.deliverSyncOnQueue(json: json)
                    continuation.resume()
                } catch {
                    continuation.resume(throwing: error)
                }
            }
        }
    }

    public func deliverSync(json: String) throws {
        try queue.sync {
            try deliverSyncOnQueue(json: json)
        }
    }

    public func drainSync() throws {
        try queue.sync {
            guard !box.isDisposed, let raw = box.rawEngine else {
                throw EngineError.disposed
            }
            let status = smush_engine_drain(raw)
            try checkStatus(status, raw: raw)
        }
    }

    public func memoryUsed() -> Int {
        queue.sync {
            guard !box.isDisposed, let raw = box.rawEngine else { return 0 }
            return smush_engine_memory_used(raw)
        }
    }

    public func dispose() {
        let boxToDispose = self.box
        queue.async {
            boxToDispose.disposeOnQueue()
        }
    }

    public func setSliceMs(_ sliceMs: UInt32) {
        let box = self.box
        queue.async {
            guard !box.isDisposed, let raw = box.rawEngine else { return }
            smush_engine_set_slice_ms(raw, sliceMs)
        }
    }

    public func disposeSync() {
        queue.sync {
            box.disposeOnQueue()
        }
    }

    private func evalSyncOnQueue(source: String, filename: String) throws {
        guard !box.isDisposed, let raw = box.rawEngine else {
            throw EngineError.disposed
        }
        let byteLen = source.utf8.count
        let status = source.withCString { srcPtr in
            filename.withCString { filePtr in
                smush_engine_eval(raw, srcPtr, byteLen, filePtr)
            }
        }
        try checkStatus(status, raw: raw)
    }

    private func startSyncOnQueue() throws {
        guard !box.isDisposed, let raw = box.rawEngine else {
            throw EngineError.disposed
        }
        let status = smush_engine_start(raw)
        try checkStatus(status, raw: raw)
    }

    private func deliverSyncOnQueue(json: String) throws {
        guard !box.isDisposed, let raw = box.rawEngine else {
            throw EngineError.disposed
        }
        let byteLen = json.utf8.count
        let status = json.withCString { ptr in
            smush_engine_deliver(raw, ptr, byteLen)
        }
        try checkStatus(status, raw: raw)
    }

    private func checkStatus(_ status: SmushStatus, raw: OpaquePointer) throws {
        switch status {
        case SMUSH_OK:
            return
        case SMUSH_ERR_EXCEPTION:
            throw EngineError.exception(lastErrorString(raw))
        case SMUSH_ERR_INTERRUPTED:
            let msg = lastErrorString(raw)
            box.disposeOnQueue()
            throw EngineError.interrupted(msg)
        case SMUSH_ERR_OOM:
            let msg = lastErrorString(raw)
            box.disposeOnQueue()
            throw EngineError.outOfMemory(msg)
        case SMUSH_ERR_TOO_LARGE:
            throw EngineError.messageTooLarge
        case SMUSH_ERR_INVALID:
            throw EngineError.invalidArgument(lastErrorString(raw))
        case SMUSH_ERR_QUOTA:
            throw EngineError.quotaExceeded
        default:
            throw EngineError.invalidArgument("Unknown SmushStatus \(status.rawValue)")
        }
    }

    private func lastErrorString(_ raw: OpaquePointer) -> String {
        guard let cStr = smush_engine_last_error(raw) else { return "" }
        return String(cString: cStr)
    }
}
