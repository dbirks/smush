plugins { alias(libs.plugins.android.application); alias(libs.plugins.compose) }
android {
    namespace = "com.smush.app"
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    buildToolsVersion = "37.0.0"
    defaultConfig { applicationId = "com.smush.app"; minSdk = 26; targetSdk = 37; versionCode = 1; versionName = "0.1"; testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner" }
    buildFeatures { compose = true }
}
dependencies {
    implementation(project(":core")); implementation(project(":quickjs"))
    // The two Compose BOM imports below stay inline coordinates: the license audit
    // (scripts/license-audit-native.mjs) maps a version-catalog BOM accessor to the runtime
    // scope, while scripts/license-map-native.json records androidx.compose:compose-bom as
    // version metadata (scope bom, no code), so moving them fails the audit gate.
    implementation(platform("androidx.compose:compose-bom:2026.12.00"))
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.compose.material3)
    implementation(libs.androidx.compose.material.icons.core)
    implementation(libs.kotlinx.serialization.json)
    testImplementation(libs.junit)
    androidTestImplementation(platform("androidx.compose:compose-bom:2026.12.00"))
    androidTestImplementation(libs.compose.ui.test.junit4)
    androidTestImplementation(libs.androidx.test.ext)
    debugImplementation(libs.compose.ui.test.manifest)
}
