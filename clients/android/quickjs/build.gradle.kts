plugins { alias(libs.plugins.android.library) }

android {
    namespace = "com.smush.quickjs"
    sourceSets.getByName("androidTest").assets.srcDir("../../../protocol/fixtures/bundles/sdk-counter")
    sourceSets.getByName("androidTest").assets.srcDir("../../../fixtures/parity")
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    buildToolsVersion = "37.0.0"
    ndkVersion = "30.0.16248370"
    defaultConfig {
        minSdk = 26
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        externalNativeBuild { cmake { } }
    }
    externalNativeBuild { cmake { path = file("src/main/cpp/CMakeLists.txt"); version = "4.1.2" } }
}
dependencies {
    androidTestImplementation(libs.androidx.test.ext)
    androidTestImplementation(libs.androidx.test.runner)
}
