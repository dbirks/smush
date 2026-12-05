package com.smush.app

import com.smush.core.RealCacheIo
import java.nio.file.Files
import java.nio.file.Path
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

/**
 * RR32-002: direct regression pin for the conflict-backoff journal itself (`ack-backoff-<n>`), which the
 * behavioural suppression tests in [AckRobustnessTest] cannot see: they drive the whole sync through
 * `HostRepository` with the real wall clock, so they only ever observe the first 1 s window and would stay
 * green if the doubling, the 1 h cap or the window arithmetic broke — the on-device symptom RR28-001 had,
 * arriving by a different route. Here [AckProgress] runs against `RealCacheIo` in a temp dir with an injected
 * `now`, so the journal bytes and the window edges are asserted literally.
 */
class AckBackoffJournalTest {
    @JvmField @Rule val tmp: TemporaryFolder = TemporaryFolder()

    private val logs = mutableListOf<String>()
    private lateinit var root: Path

    private fun progress(): AckProgress {
        root = tmp.newFolder("release").toPath()
        return AckProgress(root, RealCacheIo, logs::add)
    }

    private fun journal(sequence: Long) = root.resolve("ack-backoff-$sequence")

    private fun readJournal(sequence: Long): String =
        String(Files.readAllBytes(journal(sequence)), Charsets.UTF_8)

    @Test fun firstConflictJournalsOneSecondWindowAtTheGivenTime() {
        val p = progress()
        p.recordConflict(7, 1_700_000_000_000L)
        // The journal is "<stamped-at>\n<delay>", written by the production atomicWrite path; read back with an
        // explicit UTF-8 decode so a charset change would be caught here (RR32-002).
        assertEquals("1700000000000\n1000", readJournal(7))
        val bytes = Files.readAllBytes(journal(7))
        assertTrue("the journal is plain ASCII, so no platform charset can distort it", bytes.all { it in '0'.code.toByte()..'9'.code.toByte() || it == '\n'.code.toByte() })
    }

    @Test fun backoffWindowIsHalfOpenAtStampPlusDelay() {
        val p = progress()
        val t = 1_700_000_000_000L
        p.recordConflict(7, t)
        assertTrue("still inside the window", p.backoffActive(7, t))
        assertTrue("the last millisecond before the deadline", p.backoffActive(7, t + 999))
        assertFalse("exactly at the deadline the sequence is retried again", p.backoffActive(7, t + 1000))
        assertFalse("a year later", p.backoffActive(7, t + 31_536_000_000L))
    }

    @Test fun repeatedConflictsDoubleTheWindowAndCapAtOneHour() {
        val p = progress()
        val base = 1_700_000_000_000L
        val expected = listOf(
            1_000L, 2_000L, 4_000L, 8_000L, 16_000L, 32_000L, 64_000L, 128_000L, 256_000L, 512_000L,
            1_024_000L, 2_048_000L, 3_600_000L, 3_600_000L,
        )
        expected.forEachIndexed { index, delay ->
            val now = base + index * 10L
            p.recordConflict(7, now)
            assertEquals("$base+$index conflicts", "$now\n$delay", readJournal(7))
            // The window is measured from this conflict's own stamp.
            assertTrue(p.backoffActive(7, now + delay - 1))
            assertFalse(p.backoffActive(7, now + delay))
        }
    }

    @Test fun eachDeploymentSequenceHasItsOwnWindow() {
        val p = progress()
        val t = 1_700_000_000_000L
        p.recordConflict(7, t)
        p.recordConflict(8, t)
        p.recordConflict(8, t + 5)
        assertEquals("$t\n1000", readJournal(7))
        assertEquals("${t + 5}\n2000", readJournal(8))
        assertFalse("an unconflicted sequence never backs off", p.backoffActive(9, t))
        assertFalse("sequence 8's doubling must not leak into sequence 9", p.backoffActive(9, t + 5))
    }

    @Test fun malformedJournalIsNotActiveAndReArmsAtOneSecond() {
        val p = progress()
        val t = 1_700_000_000_000L
        Files.write(journal(7), "not-a-journal".toByteArray(Charsets.UTF_8))
        assertFalse("an unreadable journal must not suppress the retry", p.backoffActive(7, t))
        p.recordConflict(7, t)
        assertEquals("$t\n1000", readJournal(7))
    }

    /**
     * RR32-005: the window is stamped from the host wall clock, so a clock that was briefly set far ahead and
     * later corrected must not park the deployment behind a window the corrected clock can never reach.
     */
    @Test fun journalStampedInTheFutureIsDiscardedInsteadOfParkingTheSequence() {
        val p = progress()
        val ahead = 1_700_000_000_000L + 30L * 86_400_000L // a device manually dated 30 days ahead
        p.recordConflict(7, ahead)
        assertEquals("$ahead\n1000", readJournal(7))

        val corrected = 1_700_000_000_000L
        assertFalse("the corrected clock must not be held back by a future window", p.backoffActive(7, corrected))
        assertFalse("the unusable journal is deleted", Files.exists(journal(7)))

        // And it re-arms from the bottom of the progression, not from the stale delay.
        p.recordConflict(7, corrected)
        assertEquals("$corrected\n1000", readJournal(7))
        assertTrue(p.backoffActive(7, corrected + 999))
        assertTrue("the discard is diagnosable", logs.any { it.contains("clock moved backwards") })
    }

    @Test fun aJournalStampedNowSurvivesTheSameReading() {
        val p = progress()
        val t = 1_700_000_000_000L
        p.recordConflict(7, t)
        p.recordConflict(7, t) // same millisecond: still doubling, no clock-jump reset
        assertEquals("$t\n2000", readJournal(7))
        assertTrue(p.backoffActive(7, t))
    }

    /**
     * RR34-004: the writer only ever journals `1..3_600_000`, so the reader must not believe a delay
     * outside that range. `8000000000000000000` is the dangerous one because it does *not* overflow:
     * pre-fix the sequence was parked for ≈253 years. `Long.MAX_VALUE` is the other shape — it
     * overflowed `stampedAt + delay` negative, so the window vanished and the doubling journalled the
     * resulting negative delay as if it were a real backoff.
     */
    @Test fun aDelayAboveTheCapIsDiscardedRatherThanParkingTheSequence() {
        val p = progress()
        val t = 1_700_000_000_000L
        for (delay in listOf(8_000_000_000_000_000_000L, Long.MAX_VALUE, 3_600_001L)) {
            Files.write(journal(7), "$t\n$delay".toByteArray(Charsets.UTF_8))
            assertFalse("a journaled $delay ms must not suppress the retry", p.backoffActive(7, t))
            assertFalse("the unusable journal is deleted", Files.exists(journal(7)))
            assertTrue("the discard is diagnosable", logs.any { it.contains("outside 1..3600000") || it.contains("stamped before the epoch") })
            p.recordConflict(7, t)
            assertEquals("a discarded window re-arms at the bottom of the ladder", "$t\n1000", readJournal(7))
            assertTrue(p.backoffActive(7, t))
            assertFalse(p.backoffActive(7, t + 1000))
            logs.clear()
        }
    }

    /** Zero and negative delays are the same corruption from the other end, including the value the pre-fix doubling could write. */
    @Test fun aDelayBelowOneIsDiscardedRatherThanDisablingTheWindow() {
        val p = progress()
        val t = 1_700_000_000_000L
        for (delay in listOf(0L, -2L, Long.MIN_VALUE)) {
            Files.write(journal(7), "$t\n$delay".toByteArray(Charsets.UTF_8))
            assertFalse("a journaled $delay ms is not a window", p.backoffActive(7, t + 999))
            assertFalse("the unusable journal is deleted", Files.exists(journal(7)))
            p.recordConflict(7, t)
            assertEquals("$t\n1000", readJournal(7))
            logs.clear()
        }
    }

    /** A pre-epoch stamp would make `now - stampedAt` overflow; it is malformed, not a window. */
    @Test fun aJournalStampedBeforeTheEpochIsDiscarded() {
        val p = progress()
        Files.write(journal(7), "-9000000000000000000\n1000".toByteArray(Charsets.UTF_8))
        assertFalse(p.backoffActive(7, 1_700_000_000_000L))
        assertFalse("the unusable journal is deleted", Files.exists(journal(7)))
        p.recordConflict(7, 1_700_000_000_000L)
        assertEquals("1700000000000\n1000", readJournal(7))
    }

    /** The bounds themselves are legal: only what is outside `1..3_600_000` is corruption. */
    @Test fun theEdgesOfTheDelayRangeAreHonoured() {
        val p = progress()
        val t = 1_700_000_000_000L
        for (delay in listOf(1L, 1_000L, 3_600_000L)) {
            Files.write(journal(7), "$t\n$delay".toByteArray(Charsets.UTF_8))
            assertTrue("$delay ms is a real window", p.backoffActive(7, t))
            assertTrue(p.backoffActive(7, t + delay - 1))
            assertFalse(p.backoffActive(7, t + delay))
            assertTrue("a usable journal survives reading", Files.exists(journal(7)))
            // And the ladder continues from it without overflowing.
            p.recordConflict(7, t + delay)
            assertEquals("${t + delay}\n${minOf(delay * 2, 3_600_000L)}", readJournal(7))
        }
    }
}
