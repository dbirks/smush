package com.smush.core

import java.io.File
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * `:core` is a plain Kotlin/JVM module compiled against JDK 21, so Android Lint's NewApi check never sees it, yet it ships
 * inside the Android app (minSdk 26). JDK 9+ APIs that Android's runtime lacks at that level compile and pass JVM unit
 * tests here, then throw NoSuchMethodError on a device (Files.writeString in ReleaseCache did exactly that on the CI
 * emulator). This guard fails the build on the known offenders; extend the list when another one slips through.
 */
class AndroidApiLevelGuardTest {
    private val forbidden = listOf(
        Regex("""\bFiles\.(readString|writeString)\b""") to "Files.readString/writeString (JDK 11; absent on Android)",
        Regex("""\bPath\.of\(""") to "Path.of (JDK 11; use Paths.get)",
        Regex("""\b(List|Set|Map)\.of(Entries)?\(""") to "List/Set/Map.of (JDK 9; Android API 30+)",
        Regex("""\.readAllBytes\(\)""") to "InputStream.readAllBytes() (JDK 9; Android API 33+)",
        Regex("""\.transferTo\(""") to "InputStream.transferTo (JDK 9; Android API 33+)",
    )

    @Test fun mainSourcesAvoidJdkApisMissingOnAndroidMinSdk() {
        val root = File("src/main").takeIf { it.isDirectory } ?: error("run from the :core module directory")
        val hits = root.walkTopDown().filter { it.isFile && it.extension == "kt" }.flatMap { file ->
            file.readLines().withIndex().flatMap { (i, line) ->
                forbidden.filter { (re, _) -> re.containsMatchIn(line) }.map { (_, why) -> "${file.path}:${i + 1}: $why" }
            }
        }.toList()
        assertTrue("JDK APIs unavailable on Android minSdk 26:\n" + hits.joinToString("\n"), hits.isEmpty())
    }
}
