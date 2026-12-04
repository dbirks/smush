import Foundation
import XCTest
@testable import SmushCore

/// Thread-safe counters shared between the flusher cycle and the test.
private final class SuspendRecorder: @unchecked Sendable {
    private let lock = NSLock()
    private var _begins = 0
    private var _ends = 0
    private var _flushStarts = 0

    var begins: Int {
        lock.lock()
        defer { lock.unlock() }
        return _begins
    }

    var ends: Int {
        lock.lock()
        defer { lock.unlock() }
        return _ends
    }

    var flushStarts: Int {
        lock.lock()
        defer { lock.unlock() }
        return _flushStarts
    }

    func recordBegin() {
        lock.lock()
        _begins += 1
        lock.unlock()
    }

    func recordEnd() {
        lock.lock()
        _ends += 1
        lock.unlock()
    }

    func recordFlushStart() {
        lock.lock()
        _flushStarts += 1
        lock.unlock()
    }
}

/// A one-way gate the test opens to signal the flush closure.
private final class Gate: @unchecked Sendable {
    private let lock = NSLock()
    private var isOpen = false
    private var waiters: [CheckedContinuation<Void, Never>] = []

    func wait() async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            lock.lock()
            if isOpen {
                lock.unlock()
                continuation.resume()
            } else {
                waiters.append(continuation)
                lock.unlock()
            }
        }
    }

    func open() {
        lock.lock()
        isOpen = true
        let waiters = self.waiters
        self.waiters.removeAll()
        lock.unlock()
        for waiter in waiters {
            waiter.resume()
        }
    }
}

private struct FlushFailure: Error {}

final class OutboxSuspendFlusherTests: XCTestCase {
    func testFlushRunsOnBackgroundAndReleasesWindow() async {
        let recorder = SuspendRecorder()
        let flusher = OutboxSuspendFlusher(
            flush: {
                recorder.recordFlushStart()
                return OutboxFlushReport(attempted: 3, delivered: 3)
            },
            acquireBackgroundTime: {
                recorder.recordBegin()
                return SuspendBackgroundTime(end: { recorder.recordEnd() })
            },
            maximumDuration: .seconds(5)
        )

        await flusher.handleBackground()
        await flusher.waitUntilIdle()

        XCTAssertEqual(recorder.begins, 1)
        XCTAssertEqual(recorder.flushStarts, 1)
        XCTAssertEqual(recorder.ends, 1)
    }

    func testEndCalledWhenFlushFails() async {
        let recorder = SuspendRecorder()
        let flusher = OutboxSuspendFlusher(
            flush: {
                recorder.recordFlushStart()
                throw FlushFailure()
            },
            acquireBackgroundTime: {
                recorder.recordBegin()
                return SuspendBackgroundTime(end: { recorder.recordEnd() })
            },
            maximumDuration: .seconds(5)
        )

        await flusher.handleBackground()
        await flusher.waitUntilIdle()

        XCTAssertEqual(recorder.begins, 1)
        XCTAssertEqual(recorder.flushStarts, 1)
        XCTAssertEqual(recorder.ends, 1)
    }

    func testEndCalledOnExpiryAndFlushCancelled() async {
        let recorder = SuspendRecorder()
        let started = Gate()
        let flusher = OutboxSuspendFlusher(
            flush: {
                recorder.recordFlushStart()
                started.open()
                try await Task.sleep(for: .seconds(3600))
                return OutboxFlushReport()
            },
            acquireBackgroundTime: {
                recorder.recordBegin()
                return SuspendBackgroundTime(end: { recorder.recordEnd() })
            },
            maximumDuration: .milliseconds(150)
        )

        await flusher.handleBackground()
        await started.wait()
        await flusher.waitUntilIdle()

        XCTAssertEqual(recorder.begins, 1)
        // The window was released even though the flush only finished by cancellation.
        XCTAssertEqual(recorder.ends, 1)
    }

    func testSecondBackgroundWhileFlushingDoesNotStartAnotherFlush() async {
        let recorder = SuspendRecorder()
        let started = Gate()
        let done = Gate()
        let flusher = OutboxSuspendFlusher(
            flush: {
                recorder.recordFlushStart()
                started.open()
                await done.wait()
                return OutboxFlushReport(attempted: 1, delivered: 1)
            },
            acquireBackgroundTime: {
                recorder.recordBegin()
                return SuspendBackgroundTime(end: { recorder.recordEnd() })
            },
            maximumDuration: .seconds(60)
        )

        await flusher.handleBackground()
        await started.wait()
        // Second suspend transition while the first flush is still running.
        await flusher.handleBackground()
        // No waitUntilIdle() here: the first cycle is still blocked on `done`, so waiting for idle would deadlock
        // (CI 47262450676 hung here for 40 minutes).

        // Still blocked: nothing may have completed or re-started.
        XCTAssertEqual(recorder.flushStarts, 1)
        XCTAssertEqual(recorder.begins, 1)
        XCTAssertEqual(recorder.ends, 0)

        done.open()
        await flusher.waitUntilIdle()

        XCTAssertEqual(recorder.flushStarts, 1)
        XCTAssertEqual(recorder.begins, 1)
        XCTAssertEqual(recorder.ends, 1)
    }

    func testNoWindowSkipsFlush() async {
        let recorder = SuspendRecorder()
        let flusher = OutboxSuspendFlusher(
            flush: {
                recorder.recordFlushStart()
                return OutboxFlushReport()
            },
            acquireBackgroundTime: {
                recorder.recordBegin()
                return nil
            },
            maximumDuration: .seconds(5)
        )

        await flusher.handleBackground()
        await flusher.waitUntilIdle()

        XCTAssertEqual(recorder.begins, 1)
        XCTAssertEqual(recorder.flushStarts, 0)
        XCTAssertEqual(recorder.ends, 0)
    }

    func testNewFlushAllowedAfterPreviousFinished() async {
        let recorder = SuspendRecorder()
        let flusher = OutboxSuspendFlusher(
            flush: {
                recorder.recordFlushStart()
                return OutboxFlushReport()
            },
            acquireBackgroundTime: {
                recorder.recordBegin()
                return SuspendBackgroundTime(end: { recorder.recordEnd() })
            },
            maximumDuration: .seconds(5)
        )

        await flusher.handleBackground()
        await flusher.waitUntilIdle()
        await flusher.handleBackground()
        await flusher.waitUntilIdle()

        XCTAssertEqual(recorder.begins, 2)
        XCTAssertEqual(recorder.flushStarts, 2)
        XCTAssertEqual(recorder.ends, 2)
    }

    // RR9-001: a flush that ignores cancellation must not hold the window open, and must not
    // overlap the next cycle while it is still running.
    func testNonCooperativeFlushStillReleasesWindowOnTimeAndBlocksOverlap() async {
        let recorder = SuspendRecorder()
        let started = Gate()
        let release = Gate()
        let flusher = OutboxSuspendFlusher(
            flush: {
                recorder.recordFlushStart()
                started.open()
                // Ignores cancellation: only the test's gate ends it.
                await release.wait()
                return OutboxFlushReport()
            },
            acquireBackgroundTime: {
                recorder.recordBegin()
                return SuspendBackgroundTime(end: { recorder.recordEnd() })
            },
            maximumDuration: .milliseconds(150)
        )

        let clock = ContinuousClock()
        let begin = clock.now
        await flusher.handleBackground()
        await started.wait()
        await flusher.waitUntilIdle()
        let elapsed = clock.now - begin

        XCTAssertEqual(recorder.ends, 1)
        XCTAssertLessThan(elapsed, .seconds(10))

        // The abandoned flush is still running: a new suspend transition must not start another.
        await flusher.handleBackground()
        await flusher.waitUntilIdle()
        XCTAssertEqual(recorder.flushStarts, 1)
        XCTAssertEqual(recorder.begins, 1)

        // Once it returns, flushing is possible again.
        release.open()
        var restarted = false
        for _ in 0..<200 {
            await flusher.handleBackground()
            await flusher.waitUntilIdle()
            if recorder.flushStarts == 2 {
                restarted = true
                break
            }
            try? await Task.sleep(for: .milliseconds(20))
        }
        XCTAssertTrue(restarted)
        XCTAssertEqual(recorder.ends, recorder.begins)
    }

    func testPlatformExpiryEndsWindowBeforeTimer() async {
        let recorder = SuspendRecorder()
        let started = Gate()
        let expiry = SuspendExpiry()
        let flusher = OutboxSuspendFlusher(
            flush: {
                recorder.recordFlushStart()
                started.open()
                try await Task.sleep(for: .seconds(3600))
                return OutboxFlushReport()
            },
            acquireBackgroundTime: {
                recorder.recordBegin()
                return SuspendBackgroundTime(end: { recorder.recordEnd() }, expiry: expiry)
            },
            maximumDuration: .seconds(3600)
        )

        await flusher.handleBackground()
        await started.wait()
        expiry.fire()
        await flusher.waitUntilIdle()

        XCTAssertEqual(recorder.begins, 1)
        XCTAssertEqual(recorder.ends, 1)
    }
}
