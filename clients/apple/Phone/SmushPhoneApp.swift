import SmushCore
import SwiftUI

@main
struct SmushPhoneApp: App {
    @StateObject private var controller = SmushHostController(profile: .phone)

    var body: some Scene {
        WindowGroup {
            TrustedHostRootView(controller: controller)
        }
    }
}
