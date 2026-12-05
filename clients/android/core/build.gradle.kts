plugins { alias(libs.plugins.kotlin.jvm); alias(libs.plugins.serialization) }
kotlin { jvmToolchain(21) }
dependencies {
    implementation(libs.kotlinx.serialization.json)
    implementation(libs.okhttp.core)
    api(libs.tink)
    testImplementation(libs.junit)
    testImplementation(libs.okhttp.mockwebserver)
    testImplementation(libs.okhttp.tls)
}
