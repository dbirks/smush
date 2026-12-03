import AppIntents
import SwiftUI

@MainActor
final class CaptureRouter: ObservableObject {
    static let shared = CaptureRouter()
    @Published private(set) var requestCount = 0

    func requestCapture() {
        requestCount += 1
    }
}

struct OpenCaptureIntent: AppIntent {
    static var title: LocalizedStringResource = "Capture idea"
    static var openAppWhenRun = true

    @MainActor
    func perform() async throws -> some IntentResult {
        CaptureRouter.shared.requestCapture()
        return .result()
    }
}

struct CaptureShortcuts: AppShortcutsProvider {
    static var appShortcuts: [AppShortcut] {
        AppShortcut(
            intent: OpenCaptureIntent(),
            phrases: ["Capture in \(.applicationName)"],
            shortTitle: "Capture idea",
            systemImageName: "square.and.pencil"
        )
    }
}
