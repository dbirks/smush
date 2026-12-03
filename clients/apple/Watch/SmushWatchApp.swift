import SmushCore
import SwiftUI

@main
struct SmushWatchApp: App {
    @Environment(\.scenePhase) private var scenePhase
    @StateObject private var controller = SmushHostController(profile: .watch)
    @StateObject private var captureRouter = CaptureRouter.shared
    @State private var captureUnavailable = false
    private let ideaInboxId = "dev.smush.example.idea-inbox"

    var body: some Scene {
        WindowGroup {
            TrustedHostRootView(controller: controller)
                .overlay {
                    if captureUnavailable {
                        VStack {
                            Text("Idea Inbox is not installed")
                                .multilineTextAlignment(.center)
                                .accessibilityIdentifier("capture-not-installed")
                            Button("Close") { captureUnavailable = false }
                        }
                        .padding()
                        .background(.regularMaterial)
                    }
                }
                .onAppear {
                    let arguments = ProcessInfo.processInfo.arguments
                    if let index = arguments.firstIndex(of: "-smushOpenURL"),
                       arguments.indices.contains(index + 1),
                       let url = URL(string: arguments[index + 1]) {
                        route(url)
                    } else if captureRouter.requestCount > 0 {
                        openCapture()
                    }
                }
                .onOpenURL { url in route(url) }
                .onChange(of: captureRouter.requestCount) { _, _ in openCapture() }
                .onChange(of: scenePhase) { _, newPhase in
                    controller.handleScenePhase(newPhase)
                }
        }
    }

    private func route(_ url: URL) {
        guard url.scheme?.lowercased() == "smush", url.host?.lowercased() == "capture",
              url.path.isEmpty || url.path == "/" else { return }
        openCapture()
    }

    private func openCapture() {
        // Set synchronously: if bootstrap is still loading cached apps it launches Idea Inbox instead of the launcher,
        // so the default app can never replace the capture screen afterwards.
        controller.preferredLaunchAppId = ideaInboxId
        Task { @MainActor in
            await controller.refreshCachedApps()
            guard controller.installedApps.contains(where: { $0.appId == ideaInboxId }) else {
                captureUnavailable = true
                return
            }
            captureUnavailable = false
            await controller.launchCachedApp(appId: ideaInboxId)
        }
    }
}
