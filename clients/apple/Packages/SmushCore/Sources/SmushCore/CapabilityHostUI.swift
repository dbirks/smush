import Foundation

public enum NavigationAction: Sendable, Equatable {
    case push(screen: String, params: [String: JSONValue]?)
    case replace(screen: String, params: [String: JSONValue]?)
    case pop
}

public struct NavigationRoute: Sendable, Equatable {
    public let screen: String
    public let params: [String: JSONValue]?

    public init(screen: String, params: [String: JSONValue]? = nil) {
        self.screen = screen
        self.params = params
    }
}

public struct HostToastState: Sendable, Equatable, Identifiable {
    public let id: UUID
    public let appId: String
    public let text: String

    public init(id: UUID = UUID(), appId: String, text: String) {
        self.id = id
        self.appId = appId
        self.text = text
    }
}

public struct HostAlertState: Sendable, Equatable, Identifiable {
    public let id: UUID
    public let appId: String
    public let title: String
    public let message: String?
    public let buttons: [String]

    public init(id: UUID = UUID(), appId: String, title: String, message: String?, buttons: [String]) {
        self.id = id
        self.appId = appId
        self.title = title
        self.message = message
        self.buttons = buttons
    }
}

@MainActor
public protocol CapabilityHostUI: AnyObject, Sendable {
    func showToast(appId: String, text: String, durationMs: Int?)
    func showAlert(appId: String, title: String, message: String?, buttons: [String]) async -> Int?
    func record(appId: String, maxSeconds: Int, maxBytes: Int) async -> (cancelled: Bool, fileURL: URL?, durationMs: Int)
    func dictate(appId: String, prompt: String?, maxSeconds: Int) async -> (cancelled: Bool, text: String?)
    func navigate(appId: String, action: NavigationAction) async throws -> JSONValue
    func openApp(appId: String, targetAppId: String) async throws
    func listInstalledApps() -> [JSONValue]
}
