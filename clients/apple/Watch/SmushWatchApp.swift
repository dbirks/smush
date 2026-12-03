import SmushCore
import SwiftUI

@main
struct SmushWatchApp: App {
    @StateObject private var controller = SmushHostController(profile: .watch)

    var body: some Scene {
        WindowGroup {
            TrustedHostRootView(controller: controller)
        }
    }
}
