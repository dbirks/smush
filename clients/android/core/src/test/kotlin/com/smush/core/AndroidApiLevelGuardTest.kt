package com.smush.core

import java.io.File
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * Android Lint's NewApi check only sees the Android library modules (`:app`, `:quickjs`), yet `:core` is a plain
 * Kotlin/JVM module compiled against JDK 21 that ships inside the Android app (minSdk 26), and `:app` main sources are
 * the ones the host actually runs. JDK 9+ APIs that Android's runtime lacks at that level compile and pass JVM unit
 * tests here, then throw NoSuchMethodError on a device (Files.writeString in ReleaseCache did exactly that on the CI
 * emulator, and again in AckProgress for the RR28-001 backoff read). This guard fails the build on the known offenders
 * across every module that ships to a device; extend the list when another one slips through.
 *
 * Test sources under `src/test` are deliberately not scanned: `:core:test` and `:app:testDebugUnitTest` run on the
 * desktop JDK, which has all of these methods, so nothing would be caught there.
 */
class AndroidApiLevelGuardTest {
    private val forbidden = listOf(
        Regex("""\bFiles\.(readString|writeString)\b""") to "Files.readString/writeString (JDK 11; absent on Android)",
        Regex("""\bPath\.of\(""") to "Path.of (JDK 11; use Paths.get)",
        Regex("""\b(List|Set|Map)\.of(Entries)?\(""") to "List/Set/Map.of (JDK 9; Android API 30+)",
        // RR32-001: the static Files.readAllBytes(path) is API 26 and is the call the RR28-001 fix adopted, so the
        // guard must reject only the JDK 9 *stream* method (an argument-less receiver.readAllBytes()).
        Regex("""(?<!Files)\.readAllBytes\(\)""") to "InputStream.readAllBytes() (JDK 9; Android API 33+)",
        Regex("""\.transferTo\(""") to "InputStream.transferTo (JDK 9; Android API 33+)",
    )

    /** Module source roots that ship to a device, resolved from the `:core` module directory (Gradle's test CWD). */
    private val deviceSources = listOf(
        "../core/src/main" to true,
        "../app/src/main" to true,
        "../quickjs/src/main" to false,
        "../app/src/debug" to false,
        "../app/src/androidTest" to false,
    )

    @Test fun deviceSourcesAvoidJdkApisMissingOnAndroidMinSdk() {
        val bases = deviceSources.mapNotNull { (relative, required) ->
            val dir = File(relative).absoluteFile
            when {
                dir.isDirectory -> dir
                // RR32-001: a moved or renamed module must not turn the guard into a silent pass.
                required -> error("$dir does not exist: the Android API-level guard may not pass silently when a module moves")
                else -> null
            }
        }
        val hits = bases.flatMap { root ->
            root.walkTopDown().filter { it.isFile && it.extension == "kt" }.flatMap { file ->
                file.readLines().withIndex().flatMap { (i, line) ->
                    forbidden.filter { (re, _) -> re.containsMatchIn(line) }.map { (_, why) -> "${file.path}:${i + 1}: $why" }
                }
            }
        }.toList()
        assertTrue("JDK APIs unavailable on Android minSdk 26:\n" + hits.joinToString("\n"), hits.isEmpty())
    }
}
