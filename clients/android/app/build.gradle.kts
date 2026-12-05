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
    implementation(platform(libs.compose.bom))
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.compose.material3)
    implementation(libs.androidx.compose.material.icons.core)
    implementation(libs.kotlinx.serialization.json)
    testImplementation(libs.junit)
    androidTestImplementation(platform(libs.compose.bom))
    androidTestImplementation(libs.compose.ui.test.junit4)
    androidTestImplementation(libs.androidx.test.ext)
    // AC-11(a): the ack-conflict backoff device test drives the production ApiClient against an
    // in-process TLS MockWebServer, so the client, its TLS fixture helper and the server itself are
    // needed on the instrumentation classpath (okhttp itself arrives transitively through both, so it keeps
    // the single runtime scope the license map records for core).
    androidTestImplementation(libs.okhttp.mockwebserver)
    androidTestImplementation(libs.okhttp.tls)
    debugImplementation(libs.compose.ui.test.manifest)
}
