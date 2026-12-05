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
        // RR32-001 narrowed this rule to the JDK 9 *stream* method, which takes no arguments, because the static
        // Files.readAllBytes(path) is API 26 and is the call the RR28-001 fix adopted. RR34-005: the narrowing that
        // was actually shipped, `(?<!Files)\.readAllBytes\(\)`, is a *suffix* test, so it also went blind to the stream
        // call on any receiver whose name ends in "Files" — `allFiles.readAllBytes()` and `cachedFiles.readAllBytes()`
        // were caught before the fix and were invisible after it. (The comment there justified the form by claiming the
        // pre-fix rule matched the static call; it never did, because `\.readAllBytes\(\)` requires *empty*
        // parentheses — see the self-tests below.) The union of a bounded receiver name and the
        // argument-less call is maximal: every `.readAllBytes()` is caught whatever the receiver is — a name ending in
        // `Files`, a chained `foo().readAllBytes()` — and only the static call, which must pass a Path, stays allowed.
        Regex("""(?<!Files)\.readAllBytes\(\)|\b[A-Za-z_]\w*\.readAllBytes\(\)""") to "InputStream.readAllBytes() (JDK 9; Android API 33+)",
        Regex("""\.transferTo\(""") to "InputStream.transferTo (JDK 9; Android API 33+)",
    )

    /** Why [line] is device-facing forbidden, one entry per matching rule. Used by the scan and by the self-tests. */
    private fun reasons(line: String): List<String> = forbidden.filter { it.first.containsMatchIn(line) }.map { it.second }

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
                    reasons(line).map { why -> "${file.path}:${i + 1}: $why" }
                }
            }
        }.toList()
        assertTrue("JDK APIs unavailable on Android minSdk 26:\n" + hits.joinToString("\n"), hits.isEmpty())
    }

    /**
     * RR34-005: the `readAllBytes` rule is the only gate over the JDK 9 stream call in `:core` (Lint's NewApi does not
     * see that module and `android.yml` runs `:app:lintDebug` only), so a pattern change must not silently shrink what
     * it catches. These planted strings pin both halves of RR32-001's intent: every receiver form of the
     * argument-less call is caught, the two-argument static call is not.
     */
    @Test fun theStreamReadAllBytesRuleCatchesEveryReceiver() {
        val caught = listOf(
            "val bytes = allFiles.readAllBytes()", // RR34-005: invisible to the `(?<!Files)` form
            "val bytes = cachedFiles.readAllBytes()",
            "bytes = i.readAllBytes()",
            "input.readAllBytes()",
            "Files.newInputStream(path).readAllBytes()",
            "bufferedReader().readAllBytes()",
        )
        val missed = caught.filter { reasons(it).isEmpty() }
        assertTrue("the readAllBytes rule stopped catching:\n" + missed.joinToString("\n"), missed.isEmpty())
    }

    /** The API 26 static call the RR28-001 fix adopted must stay allowed, in every spelling the repo uses. */
    @Test fun theStaticFilesReadAllBytesCallStaysAllowed() {
        val allowed = listOf(
            "String(Files.readAllBytes(path), Charsets.UTF_8)",
            "val bytes = Files.readAllBytes(f.toPath())",
            "Files.readAllBytes(journal(sequence))",
            // A non-empty argument list is what separates the two calls; an unrelated receiver is fine.
            "Files.readAllBytes(root.resolve(\"bundle.json\"))",
        )
        val flagged = allowed.filter { reasons(it).isNotEmpty() }
        assertTrue("the guard must allow the static call, flagged:\n" + flagged.joinToString("\n"), flagged.isEmpty())
    }
}
