import Foundation

public enum AckTransitionError: Error, LocalizedError, Sendable, Equatable {
    case invalidTransition(from: DeviceAckStatus, to: DeviceAckStatus)

    public var errorDescription: String? {
        switch self {
        case .invalidTransition(let from, let to):
            return "Invalid deployment ack transition: \(from.rawValue) -> \(to.rawValue)"
        }
    }
}

/// Enforces the deployment ack state machine defined by `internal/releases/deploy.go`:
/// - `queued -> downloading -> activating -> healthy | failed`
/// - `any -> blocked | failed` (except from terminal `rolled_back`)
/// - `healthy | failed -> rolled_back` (when local fallback activates previous generation)
public struct AckStateMachine: Sendable, Equatable {
    public struct TransitionRecord: Sendable, Equatable {
        public let status: DeviceAckStatus
        public let observedGeneration: Int?
        public let detail: String?

        public init(status: DeviceAckStatus, observedGeneration: Int? = nil, detail: String? = nil) {
            self.status = status
            self.observedGeneration = observedGeneration
            self.detail = detail
        }
    }

    public let appUuid: String
    public let sequence: Int
    public private(set) var currentStatus: DeviceAckStatus
    public private(set) var history: [TransitionRecord] = []

    public init(appUuid: String, sequence: Int, initialStatus: DeviceAckStatus = .queued) {
        self.appUuid = appUuid
        self.sequence = sequence
        self.currentStatus = initialStatus
    }

    public static func isAllowed(from: DeviceAckStatus, to: DeviceAckStatus) -> Bool {
        if from == .rolledBack {
            return false
        }
        if to == .blocked || to == .failed {
            return true
        }
        switch (from, to) {
        case (.queued, .downloading),
             (.downloading, .activating),
             (.activating, .healthy),
             (.healthy, .rolledBack),
             (.failed, .rolledBack):
            return true
        default:
            return false
        }
    }

    @discardableResult
    public mutating func transition(
        to next: DeviceAckStatus,
        observedGeneration: Int? = nil,
        detail: String? = nil
    ) throws -> DeviceAckRequest {
        guard Self.isAllowed(from: currentStatus, to: next) else {
            throw AckTransitionError.invalidTransition(from: currentStatus, to: next)
        }
        currentStatus = next
        history.append(TransitionRecord(status: next, observedGeneration: observedGeneration, detail: detail))
        return DeviceAckRequest(
            appUuid: appUuid,
            sequence: sequence,
            status: next,
            observedGeneration: observedGeneration,
            detail: detail
        )
    }
}
