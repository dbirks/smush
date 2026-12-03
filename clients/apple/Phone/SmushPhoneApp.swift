import SmushCore
import SwiftUI

@main
struct SmushPhoneApp: App {
    @Environment(\.scenePhase) private var scenePhase
    @StateObject private var controller = SmushHostController(profile: .phone)

    var body: some Scene {
        WindowGroup {
            TrustedHostRootView(controller: controller)
                .onChange(of: scenePhase) { _, newPhase in
                    controller.handleScenePhase(newPhase)
                }
        }
    }
}
