import SmushCore
import SwiftUI

@main
struct SmushWatchApp: App {
    @Environment(\.scenePhase) private var scenePhase
    @StateObject private var controller = SmushHostController(profile: .watch)

    var body: some Scene {
        WindowGroup {
            TrustedHostRootView(controller: controller)
                .onChange(of: scenePhase) { _, newPhase in
                    controller.handleScenePhase(newPhase)
                }
        }
    }
}
