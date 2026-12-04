import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

private final class TestClock: @unchecked Sendable {
    private let lock = NSLock()
    private var nowValue: Int64

    init(_ initial: Int64 = 1_000) {
        self.nowValue = initial
    }

    func now() -> Int64 {
        lock.lock()
        defer { lock.unlock() }
        return nowValue
    }

    func set(_ value: Int64) {
        lock.lock()
        nowValue = value
        lock.unlock()
    }
}

private final class SendLog: @unchecked Sendable {
    private let lock = NSLock()
    var keys: [String] = []
    var committedKeys: Set<String> = []
    var items: [OutboxItem] = []

    func record(_ item: OutboxItem) {
        lock.lock()
        keys.append(item.idempotencyKey)
        committedKeys.insert(item.idempotencyKey)
        items.append(item)
        lock.unlock()
    }
}

private final class ToggleFlag: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Bool

    init(_ value: Bool) {
        self.value = value
    }

    func get() -> Bool {
        lock.lock()
        defer { lock.unlock() }
        return value
    }

    func set(_ newValue: Bool) {
        lock.lock()
        value = newValue
        lock.unlock()
    }
}

/// Store wrapper that refuses `.sent` writes while `fault` is on, modelling the
/// `SmushError(.INTERNAL)` a full disk raises in `SQLiteOutboxStore`. `InMemoryOutboxStore`
/// discards staged rows when the block throws, so the aborted settle write leaves the
/// committed row untouched exactly like a refused commit.
private final class MarkSentFaultStore: @unchecked Sendable, OutboxStore {
    private let base = InMemoryOutboxStore()
    private let fault: ToggleFlag

    init(fault: ToggleFlag) {
        self.fault = fault
    }

    func transaction<T>(_ block: (any OutboxTransaction) throws -> T) throws -> T {
        let faultActive = fault.get()
        return try base.transaction { tx in
            try block(MarkSentFaultTransaction(base: tx, faultActive: faultActive))
        }
    }
}

private final class MarkSentFaultTransaction: OutboxTransaction {
    private let base: any OutboxTransaction
    private let faultActive: Bool

    init(base: any OutboxTransaction, faultActive: Bool) {
        self.base = base
        self.faultActive = faultActive
    }

    func all() throws -> [OutboxItem] {
        return try base.all()
    }

    func put(_ item: OutboxItem) throws {
        if faultActive && item.status == .sent {
            throw SmushError(code: .INTERNAL, message: "simulated disk full while recording delivery")
        }
        try base.put(item)
    }

    func delete(id: String) throws {
        try base.delete(id: id)
    }

    func deleteApp(_ appId: String) throws {
        try base.deleteApp(appId)
    }
}

private final class OutboxMockRouter: @unchecked Sendable {
    static let shared = OutboxMockRouter()
    private let lock = NSLock()
    private var handler: (@Sendable (URLRequest) throws -> (HTTPURLResponse, Data))?

    func setHandler(_ handler: (@Sendable (URLRequest) throws -> (HTTPURLResponse, Data))?) {
        lock.lock()
        self.handler = handler
        lock.unlock()
    }

    func handle(_ request: URLRequest) throws -> (HTTPURLResponse, Data) {
        lock.lock()
        let fn = handler
        lock.unlock()
        guard let fn else {
            throw URLError(.cannotConnectToHost)
        }
        return try fn(request)
    }
}

private final class OutboxMockURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        do {
            let (response, data) = try OutboxMockRouter.shared.handle(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

private final class OutboxMockServerState: @unchecked Sendable {
    private let lock = NSLock()
    let signer = Curve25519.Signing.PrivateKey()
    let baseURL = URL(string: "https://outbox-mock.smush.invalid:8443")!
    let serverId = "srv-outbox-1"
    let deviceId = "dev-outbox-1"
    let appId = "dev.smush.inbox"
    let appUuid = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

    var syncPayload: DeviceSyncResponse?
    var objects: [String: Data] = [:]
    var jobSubmissions: [(path: String, idempotencyHeader: String?, authHeader: String?, dpopHeader: String?, body: JSONValue)] = []
    var recordedRequests: [(method: String, path: String, query: String?, idempotencyHeader: String?, authHeader: String?, dpopHeader: String?, body: Data)] = []
    var replayChallengeNonceOnce: String?

    func withLock<T>(_ body: (OutboxMockServerState) throws -> T) rethrows -> T {
        lock.lock()
        defer { lock.unlock() }
        return try body(self)
    }
}

final class OutboxTests: XCTestCase {
    private let defaultPair = OutboxPairing(serverId: "server-a", deviceId: "device-a")

    override func tearDown() {
        OutboxMockRouter.shared.setHandler(nil)
        super.tearDown()
    }

    private func assertSmushError(
        _ expected: SmushErrorCode,
        file: StaticString = #filePath,
        line: UInt = #line,
        _ block: () async throws -> Void
    ) async {
        do {
            try await block()
            XCTFail("Expected SmushError.\(expected.rawValue)", file: file, line: line)
        } catch let err as SmushError {
            XCTAssertEqual(err.code, expected, file: file, line: line)
        } catch {
            XCTFail("Expected SmushError.\(expected.rawValue), got \(error)", file: file, line: line)
        }
    }

    func testEnqueueRequiresServerIdentity() async throws {
        let broker = CapabilityBroker()
        let context = CapabilityBroker.AppContext(
            appId: "dev.smush.test", deviceId: "device-test", generation: 1,
            grantedCapabilities: ["outbox"]
        )
        let response = await broker.handle(
            BridgeRequest(requestId: "unpaired", method: "outbox.enqueue", args: [
                "operation": "jobs.submit", "payload": ["type": "test", "input": [:]],
                "idempotencyKey": "fake-key-unpaired"
            ]), context: context
        )
        XCTAssertFalse(response.ok)
        XCTAssertEqual(response.error?.code, .UNAVAILABLE)
    }

    func testReplayRequiresCertificatePin() async throws {
        let state = OutboxMockServerState()
        let client = APIClient(configuration: .ephemeral)
        let item = OutboxItem(
            id: "10000000-0000-4000-8000-000000000001", appId: state.appId,
            appUuid: state.appUuid, serverId: state.serverId, deviceId: state.deviceId,
            targetGeneration: 1, operation: "jobs.submit", payload: #"{"type":"test","input":{}}"#,
            idempotencyKey: "fake-key-replay", createdAtMs: 1
        )
        do {
            try await OutboxReplayHTTP.send(item: item, baseURL: state.baseURL,
                accessToken: "fake-token", deviceKey: DeviceKey.ephemeralForTesting(), apiClient: client)
            XCTFail("Expected missing pin to fail")
        } catch APIClientError.untrustedServerCertificate {
            // Expected before any request is sent.
        } catch {
            XCTFail("Unexpected error: \(error)")
        }
    }

    func testPersistedBeforeResolveAndSurvivesSQLiteReopen() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-outbox-sqlite-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }
        let dbURL = tempDir.appendingPathComponent("outbox.sqlite", isDirectory: false)

        let firstStore = try SQLiteOutboxStore(dbURL: dbURL)
        let clock = TestClock(1_000)
        let firstBox = Outbox(store: firstStore, nowMs: { clock.now() }, jitter: { 1.0 })

        let enqueued = try await firstBox.enqueue(
            appId: "app",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: #"{"type":"research","input":{"text":"hello"}}"#,
            idempotencyKey: "fake-key-0001",
            target: "worker-1"
        )
        XCTAssertEqual(enqueued.status, .pending)
        XCTAssertEqual(enqueued.bridgeStatus, "queued_local")
        XCTAssertTrue(Outbox.isValidUUID(enqueued.id))

        // Verify durable commit is already visible to an independent SQLite reader before closing firstStore.
        let concurrentReader = try SQLiteOutboxStore(dbURL: dbURL)
        let concurrentBox = Outbox(store: concurrentReader, nowMs: { clock.now() }, jitter: { 1.0 })
        let concurrentItems = try await concurrentBox.items(appId: "app")
        XCTAssertEqual(concurrentItems, [enqueued])
        concurrentReader.close()

        // Simulate process restart: close first store, reopen fresh SQLiteOutboxStore and flush.
        firstStore.close()
        let reopenedStore = try SQLiteOutboxStore(dbURL: dbURL)
        defer { reopenedStore.close() }
        let reopenedBox = Outbox(store: reopenedStore, nowMs: { clock.now() }, jitter: { 1.0 })

        let persisted = try await reopenedBox.items(appId: "app")
        XCTAssertEqual(persisted, [enqueued])

        let report = try await reopenedBox.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { _ in }
        )
        XCTAssertEqual(report.delivered, 1)
        let afterFlush = try await reopenedBox.items(appId: "app")
        XCTAssertEqual(afterFlush.singleOrNil()?.status, .sent)
        XCTAssertEqual(afterFlush.singleOrNil()?.bridgeStatus, "delivered")

        // Verify `.sending` left behind by a mid-request crash is also recovered on restart.
        let sendingItem = OutboxItem(
            id: UUID().uuidString.lowercased(),
            appId: "app",
            serverId: defaultPair.serverId,
            deviceId: defaultPair.deviceId,
            targetGeneration: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-crash",
            createdAtMs: 2_000,
            status: .sending
        )
        try reopenedStore.transaction { tx in
            try tx.put(sendingItem)
        }
        reopenedStore.close()

        let thirdStore = try SQLiteOutboxStore(dbURL: dbURL)
        defer { thirdStore.close() }
        let thirdBox = Outbox(store: thirdStore, nowMs: { clock.now() }, jitter: { 1.0 })
        let sendLog = SendLog()
        _ = try await thirdBox.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertEqual(sendLog.keys, ["fake-key-crash"])
        let recovered = try await thirdBox.status(appId: "app", id: sendingItem.id).items.first
        XCTAssertEqual(recovered?.status, .sent)
    }

    func testLostResponseRetriesWithSameIdempotencyKey() async throws {
        let store = InMemoryOutboxStore()
        let clock = TestClock(1_000)
        let box = Outbox(store: store, nowMs: { clock.now() }, jitter: { 1.0 })
        _ = try await box.enqueue(
            appId: "app",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-1"
        )

        let sendLog = SendLog()
        let failResponse = ToggleFlag(true)

        // Server commits request, then response is lost before client receives 200.
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in
                sendLog.record(item)
                if failResponse.get() {
                    throw URLError(.networkConnectionLost)
                }
            }
        )

        let fetched1 = try await box.items(appId: "app").first
        let afterLoss = try XCTUnwrap(fetched1)
        XCTAssertEqual(afterLoss.status, .pending)
        XCTAssertEqual(afterLoss.attempts, 1)
        XCTAssertEqual(afterLoss.nextAttemptAtMs, 3_000)
        XCTAssertEqual(afterLoss.lastError, "delivery failed")

        // Before nextAttemptAtMs, flush must defer without re-sending.
        clock.set(2_500)
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertEqual(sendLog.keys, ["fake-key-1"])

        // At nextAttemptAtMs, retry succeeds with the exact same idempotencyKey.
        clock.set(3_000)
        failResponse.set(false)
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertEqual(sendLog.keys, ["fake-key-1", "fake-key-1"])
        XCTAssertEqual(sendLog.committedKeys.count, 1)
        let fetched2 = try await box.items(appId: "app").first
        let delivered = try XCTUnwrap(fetched2)
        XCTAssertEqual(delivered.status, .sent)
        XCTAssertNil(delivered.lastError)
    }

    func testMarkSentWriteFailureKeepsDeliveredItemRetryable() async throws {
        // Android parity (core Outbox.kt generic catch): the send succeeded, so a store
        // fault on the mark-`.sent` write must requeue, never terminalise the delivered row.
        let fault = ToggleFlag(true)
        let clock = TestClock(1_000)
        let box = Outbox(store: MarkSentFaultStore(fault: fault), nowMs: { clock.now() }, jitter: { 1.0 })
        let enqueued = try await box.enqueue(
            appId: "app",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-marksent"
        )

        let sendLog = SendLog()
        let report = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertEqual(report.attempted, 1)
        XCTAssertEqual(report.delivered, 0)
        XCTAssertEqual(report.failed, 1)

        let stuckRows = try await box.items(appId: "app").first
        let requeued = try XCTUnwrap(stuckRows)
        XCTAssertEqual(requeued.id, enqueued.id)
        XCTAssertEqual(requeued.status, .pending)
        XCTAssertEqual(requeued.attempts, 1)
        XCTAssertEqual(requeued.nextAttemptAtMs, 3_000)
        XCTAssertNotNil(requeued.lastError)

        // The server already applied the action; the replay reuses the same idempotency key
        // and settles once the store accepts writes again.
        fault.set(false)
        clock.set(3_000)
        let retryReport = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertEqual(retryReport.delivered, 1)
        XCTAssertEqual(sendLog.keys, ["fake-key-marksent", "fake-key-marksent"])
        XCTAssertEqual(sendLog.committedKeys.count, 1)

        let settledRows = try await box.items(appId: "app").first
        let settled = try XCTUnwrap(settledRows)
        XCTAssertEqual(settled.status, .sent)
        XCTAssertNil(settled.lastError)
    }

    func testDuplicateKeyAndCancelRules() async throws {
        let box = Outbox(store: InMemoryOutboxStore(), nowMs: { 1_000 }, jitter: { 1.0 })
        let first = try await box.enqueue(
            appId: "app",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-dup"
        )
        let duplicate = try await box.enqueue(
            appId: "app",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-dup"
        )
        XCTAssertEqual(duplicate.id, first.id)

        // Same key with mismatched payload/operation/target/generation/pairing must return CONFLICT.
        await assertSmushError(.CONFLICT) {
            _ = try await box.enqueue(
                appId: "app",
                pairing: defaultPair,
                generation: 1,
                operation: "jobs.submit",
                payload: "[]",
                idempotencyKey: "fake-key-dup"
            )
        }
        await assertSmushError(.CONFLICT) {
            _ = try await box.enqueue(
                appId: "app",
                pairing: defaultPair,
                generation: 2,
                operation: "jobs.submit",
                payload: "{}",
                idempotencyKey: "fake-key-dup"
            )
        }

        let cancelled = try await box.cancel(appId: "app", id: first.id)
        XCTAssertEqual(cancelled.status, .cancelled)
        XCTAssertEqual(cancelled.bridgeStatus, "cancelled")

        // Cancelling is idempotent for already-cancelled items.
        let cancelledAgain = try await box.cancel(appId: "app", id: first.id)
        XCTAssertEqual(cancelledAgain.status, .cancelled)

        // Cancelled item is never sent.
        let sendLog = SendLog()
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertTrue(sendLog.keys.isEmpty)

        // Delivered item cannot be cancelled or retried.
        let second = try await box.enqueue(
            appId: "app",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-sent"
        )
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { _ in }
        )
        await assertSmushError(.CONFLICT) {
            _ = try await box.cancel(appId: "app", id: second.id)
        }
        await assertSmushError(.CONFLICT) {
            _ = try await box.retry(appId: "app", id: second.id)
        }
        await assertSmushError(.NOT_FOUND) {
            _ = try await box.cancel(appId: "app", id: "00000000-0000-4000-8000-000000000099")
        }
    }

    func testOtherServerRevokedGrantAndGenerationConflictBlockDelivery() async throws {
        let box = Outbox(store: InMemoryOutboxStore(), nowMs: { 1_000 }, jitter: { 1.0 })
        let enqueued = try await box.enqueue(
            appId: "app",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: #"{"type":"sync","input":{}}"#,
            idempotencyKey: "fake-key-guard"
        )
        let sendLog = SendLog()

        // Different serverId must not send.
        _ = try await box.flush(
            pairing: OutboxPairing(serverId: "server-b", deviceId: "device-a"),
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertTrue(sendLog.keys.isEmpty)
        let fetched3 = try await box.items(appId: "app").first
        var current = try XCTUnwrap(fetched3)
        XCTAssertEqual(current.status, .pending)
        XCTAssertEqual(current.lastError, "belongs to another server")

        // Different deviceId must not send.
        _ = try await box.flush(
            pairing: OutboxPairing(serverId: "server-a", deviceId: "device-b"),
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertTrue(sendLog.keys.isEmpty)
        let fetched4 = try await box.items(appId: "app").first
        current = try XCTUnwrap(fetched4)
        XCTAssertEqual(current.lastError, "belongs to another server")

        // Generation mismatch marks item as conflict (bridge status: blocked).
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 2 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertTrue(sendLog.keys.isEmpty)
        let fetched5 = try await box.items(appId: "app").first
        current = try XCTUnwrap(fetched5)
        XCTAssertEqual(current.status, .conflict)
        XCTAssertEqual(current.bridgeStatus, "blocked")
        XCTAssertEqual(current.lastError, "generation mismatch")

        // Retry resets status without rewriting payload or idempotency key.
        let retried = try await box.retry(appId: "app", id: enqueued.id)
        XCTAssertEqual(retried.status, .pending)
        XCTAssertEqual(retried.payload, enqueued.payload)
        XCTAssertEqual(retried.idempotencyKey, enqueued.idempotencyKey)

        // Revoked grant marks item as failed with DENIED.
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in false },
            send: { item in sendLog.record(item) }
        )
        XCTAssertTrue(sendLog.keys.isEmpty)
        let fetched6 = try await box.items(appId: "app").first
        current = try XCTUnwrap(fetched6)
        XCTAssertEqual(current.status, .failed)
        XCTAssertEqual(current.lastError, "DENIED")
    }

    func testExponentialBackoffCapJitterAndMaxAttempts() async throws {
        let clock = TestClock(1_000)
        let box = Outbox(store: InMemoryOutboxStore(), nowMs: { clock.now() }, jitter: { 1.0 })
        _ = try await box.enqueue(
            appId: "app",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-backoff"
        )

        for index in 0..<8 {
            let startNow = clock.now()
            _ = try await box.flush(
                pairing: defaultPair,
                generation: { _ in 1 },
                allowed: { _, _ in true },
                send: { _ in throw URLError(.timedOut) }
            )
            let fetched7 = try await box.items(appId: "app").first
            let item = try XCTUnwrap(fetched7)
            let expectedAttempt = index + 1
            XCTAssertEqual(item.attempts, expectedAttempt)
            XCTAssertEqual(item.nextAttemptAtMs, startNow + Int64(1 << expectedAttempt) * 1000)
            XCTAssertEqual(item.status, expectedAttempt == 8 ? .failed : .pending)
            clock.set(item.nextAttemptAtMs)
        }

        // Attempt 9 must not run once status is `.failed`.
        let sendLog = SendLog()
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertTrue(sendLog.keys.isEmpty)

        // Verify 15-minute (900_000 ms) cap and 0.8..1.2 jitter bounds.
        XCTAssertEqual(Outbox.backoffDelayMs(attempt: 1, jitterFactor: 0.8), 1_600)
        XCTAssertEqual(Outbox.backoffDelayMs(attempt: 1, jitterFactor: 1.2), 2_400)
        XCTAssertEqual(Outbox.backoffDelayMs(attempt: 1, jitterFactor: 0.1), 1_600)
        XCTAssertEqual(Outbox.backoffDelayMs(attempt: 1, jitterFactor: 9.0), 2_400)
        XCTAssertEqual(Outbox.backoffDelayMs(attempt: 10, jitterFactor: 1.0), 900_000)
        XCTAssertEqual(Outbox.backoffDelayMs(attempt: 12, jitterFactor: 1.2), 900_000)
        XCTAssertEqual(Outbox.backoffDelayMs(attempt: 12, jitterFactor: 0.8), 720_000)
    }

    func testQuotasRowsAndBytesPerApp() async throws {
        let clock = TestClock(1_000_000_000)
        let rowBox = Outbox(store: InMemoryOutboxStore(), nowMs: { clock.now() }, jitter: { 1.0 })
        for i in 0..<512 {
            _ = try await rowBox.enqueue(
                appId: "app-rows",
                appUuid: "11111111-2222-4333-8444-111111111111",
                pairing: defaultPair,
                generation: 1,
                operation: "jobs.submit",
                payload: "{}",
                idempotencyKey: "fake-key-\(i)"
            )
        }
        await assertSmushError(.QUOTA) {
            _ = try await rowBox.enqueue(
                appId: "app-rows",
                appUuid: "11111111-2222-4333-8444-111111111111",
                pairing: defaultPair,
                generation: 1,
                operation: "jobs.submit",
                payload: "{}",
                idempotencyKey: "fake-key-over"
            )
        }
        // Separate app has its own quota.
        _ = try await rowBox.enqueue(
            appId: "app-other",
            appUuid: "11111111-2222-4333-8444-222222222222",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-other-app"
        )

        // Terminal (delivered / cancelled / failed) rows do not count toward the 512 active quota.
        let allRows = try await rowBox.items(appId: "app-rows")
        _ = try await rowBox.cancel(appId: "app-rows", id: try XCTUnwrap(allRows.first?.id))
        _ = try await rowBox.enqueue(
            appId: "app-rows",
            appUuid: "11111111-2222-4333-8444-111111111111",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-after-cancel"
        )

        // Flush remaining pending rows to delivered; quota frees up and terminal rows > 7 days are pruned.
        _ = try await rowBox.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { _ in }
        )
        _ = try await rowBox.enqueue(
            appId: "app-rows",
            appUuid: "11111111-2222-4333-8444-111111111111",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-after-sent"
        )

        // Advance clock by > 7 days: terminal rows older than 7 days are pruned, while non-terminal rows stay.
        clock.set(1_000_000_000 + Outbox.terminalRetentionMs + 1)
        _ = try await rowBox.enqueue(
            appId: "app-rows",
            appUuid: "11111111-2222-4333-8444-111111111111",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-after-prune"
        )
        let remainingAfterPrune = try await rowBox.items(appId: "app-rows")
        XCTAssertEqual(
            Set(remainingAfterPrune.map(\.idempotencyKey)),
            ["fake-key-after-sent", "fake-key-after-prune"]
        )

        let byteBox = Outbox(store: InMemoryOutboxStore(), nowMs: { 1_000 }, jitter: { 1.0 })
        let maxChunk = String(repeating: "x", count: 262_144)
        for i in 0..<20 {
            _ = try await byteBox.enqueue(
                appId: "app-bytes",
                pairing: defaultPair,
                generation: 1,
                operation: "jobs.submit",
                payload: maxChunk,
                idempotencyKey: "fake-byte-\(i)"
            )
        }
        await assertSmushError(.QUOTA) {
            _ = try await byteBox.enqueue(
                appId: "app-bytes",
                pairing: defaultPair,
                generation: 1,
                operation: "jobs.submit",
                payload: "x",
                idempotencyKey: "fake-byte-over"
            )
        }
    }

    func testPruneCapsTerminalRowsKeepingNewestAndNeverTouchesPending() async throws {
        let cap = Outbox.maxTerminalItemsPerApp
        let now: Int64 = 1_000_000_000
        let pair = defaultPair

        func seed(
            _ store: InMemoryOutboxStore,
            appId: String,
            id: String,
            status: OutboxStatus,
            createdAtMs: Int64
        ) throws {
            try store.transaction { tx in
                try tx.put(OutboxItem(
                    id: id,
                    appId: appId,
                    serverId: pair.serverId,
                    deviceId: pair.deviceId,
                    targetGeneration: 1,
                    operation: "jobs.submit",
                    payload: "{}",
                    idempotencyKey: "fake-key-\(id)",
                    createdAtMs: createdAtMs,
                    status: status
                ))
            }
        }

        let terminalStatuses: [OutboxStatus] = [.sent, .failed, .cancelled]
        var terminalIds: [String] = []

        let clock = TestClock(now)
        let store = InMemoryOutboxStore()
        let box = Outbox(store: store, nowMs: { clock.now() }, jitter: { 1.0 })

        // cap + 10 in-window terminal rows, oldest first (all newer than the 7-day cutoff).
        for i in 0..<(cap + 10) {
            let id = String(format: "terminal-%04d", Int32(i))
            terminalIds.append(id)
            try seed(store, appId: "app-cap", id: id, status: terminalStatuses[i % 3],
                     createdAtMs: now - Int64((cap + 10 - i) * 1_000))
        }
        // Non-terminal rows that must survive the count cap.
        let nonTerminalIds: [(String, OutboxStatus)] = [
            ("pending-0", .pending), ("pending-1", .pending), ("pending-2", .pending),
            ("sending-0", .sending), ("conflict-0", .conflict),
        ]
        for (offset, entry) in nonTerminalIds.enumerated() {
            try seed(store, appId: "app-cap", id: entry.0, status: entry.1,
                     createdAtMs: now - Int64(offset) * 1_000)
        }

        // enqueue runs the prune first, so the trigger row itself must survive as pending.
        _ = try await box.enqueue(
            appId: "app-cap",
            pairing: pair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-cap-trigger"
        )

        let rows = try await box.items(appId: "app-cap")
        let keptTerminal = rows.filter { $0.status.isTerminal }
        XCTAssertEqual(keptTerminal.count, cap)
        // The 10 oldest terminal rows are gone; the newest cap survive.
        XCTAssertEqual(Set(keptTerminal.map(\.id)), Set(terminalIds.suffix(cap)))
        let keptIds = Set(rows.map(\.id))
        for (id, _) in nonTerminalIds {
            XCTAssertTrue(keptIds.contains(id), "\(id) must survive pruning")
        }
        // 3 seeded pending rows + the enqueue trigger remain pending; sending/conflict stay non-terminal.
        XCTAssertEqual(rows.filter { $0.status == .pending }.count, 4)
        XCTAssertEqual(rows.count, cap + nonTerminalIds.count + 1)

        // flush enforces the same cap on its prune pass.
        let flushStore = InMemoryOutboxStore()
        let flushBox = Outbox(store: flushStore, nowMs: { now }, jitter: { 1.0 })
        for i in 0..<(cap + 10) {
            try seed(flushStore, appId: "app-cap", id: String(format: "terminal-%04d", Int32(i)),
                     status: terminalStatuses[i % 3], createdAtMs: now - Int64((cap + 10 - i) * 1_000))
        }
        let report = try await flushBox.flush(
            pairing: pair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { _ in }
        )
        XCTAssertEqual(report.attempted, 0)
        let flushRows = try await flushBox.items(appId: "app-cap")
        XCTAssertEqual(flushRows.count, cap)
        XCTAssertTrue(flushRows.allSatisfy { $0.status.isTerminal })
    }

    func testCapabilityBrokerOutboxMethodsAndGrants() async throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-broker-outbox-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempDir) }

        let broker = CapabilityBroker(baseDirectory: tempDir)
        let deniedCtx = CapabilityBroker.AppContext(
            appId: "dev.smush.notes",
            deviceId: "dev-1",
            generation: 1,
            grantedCapabilities: ["log"],
            serverId: "srv-1"
        )
        let deniedResp = await broker.handle(
            BridgeRequest(
                requestId: "b0",
                method: "outbox.enqueue",
                args: [
                    "operation": "jobs.submit",
                    "payload": ["type": "t", "input": ["k": "v"]],
                    "idempotencyKey": "fake-key-0001"
                ]
            ),
            context: deniedCtx
        )
        XCTAssertFalse(deniedResp.ok)
        XCTAssertEqual(deniedResp.error?.code, .DENIED)

        let ctx = CapabilityBroker.AppContext(
            appId: "dev.smush.notes",
            deviceId: "dev-1",
            generation: 1,
            grantedCapabilities: ["outbox"],
            serverId: "srv-1"
        )
        let enqResp = await broker.handle(
            BridgeRequest(
                requestId: "b1",
                method: "outbox.enqueue",
                args: [
                    "operation": "jobs.submit",
                    "payload": ["type": "research", "input": ["ideaId": "123"]],
                    "idempotencyKey": "fake-key-0002",
                    "target": "default"
                ]
            ),
            context: ctx
        )
        XCTAssertTrue(enqResp.ok)
        let itemId = try XCTUnwrap(enqResp.result?["id"]?.stringValue)
        XCTAssertEqual(enqResp.result?["status"]?.stringValue, "queued_local")

        let statusResp = await broker.handle(
            BridgeRequest(requestId: "b2", method: "outbox.status", args: ["id": .string(itemId)]),
            context: ctx
        )
        XCTAssertTrue(statusResp.ok)
        XCTAssertEqual(statusResp.result?["pending"]?.intValue, 1)
        let statusItem = try XCTUnwrap(statusResp.result?["items"]?.arrayValue?.first)
        XCTAssertEqual(statusItem["id"]?.stringValue, itemId)
        XCTAssertEqual(statusItem["operation"]?.stringValue, "jobs.submit")
        XCTAssertEqual(statusItem["status"]?.stringValue, "queued_local")
        XCTAssertEqual(statusItem["attempts"]?.intValue, 0)
        XCTAssertEqual(statusItem["target"]?.stringValue, "default")
        XCTAssertNotNil(statusItem["capturedAt"]?.stringValue)

        let cancelResp = await broker.handle(
            BridgeRequest(requestId: "b3", method: "outbox.cancel", args: ["id": .string(itemId)]),
            context: ctx
        )
        XCTAssertTrue(cancelResp.ok)
        XCTAssertEqual(cancelResp.result?["status"]?.stringValue, "cancelled")

        let retryResp = await broker.handle(
            BridgeRequest(requestId: "b4", method: "outbox.retry", args: ["id": .string(itemId)]),
            context: ctx
        )
        XCTAssertTrue(retryResp.ok)
        XCTAssertEqual(retryResp.result?["status"]?.stringValue, "queued_local")

        let missingResp = await broker.handle(
            BridgeRequest(
                requestId: "b5",
                method: "outbox.status",
                args: ["id": "00000000-0000-4000-8000-000000000099"]
            ),
            context: ctx
        )
        XCTAssertFalse(missingResp.ok)
        XCTAssertEqual(missingResp.error?.code, .NOT_FOUND)
    }

    @MainActor
    func testSyncServiceFlushesOutboxAfterSyncWithGrantAndGenerationChecks() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-sync-outbox-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let clock = TestClock(1_767_225_590_000)
        let state = OutboxMockServerState()
        let entrySource = try TestResources.loadString(name: "hello", ext: "js")
        let entryData = Data(entrySource.utf8)
        let entryHash = "sha256:" + entryData.sha256Hex()
        state.objects[entryHash] = entryData

        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let rel1 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: entryData,
            signer: state.signer
        )
        let rel2 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 2,
            entryData: entryData,
            signer: state.signer
        )

        func grantEntry(_ cap: String, decision: String) -> JSONValue {
            .object([
                "appId": .string(state.appId),
                "appUuid": .string(state.appUuid),
                "capability": .string(cap),
                "decision": .string(decision),
                "expiresAt": .string("2026-01-01T00:00:00Z")
            ])
        }

        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: state.serverId,
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Inbox",
                    isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: entryHash, bytes: Int64(entryData.count), kind: "entry")]
                )
            ],
            grants: [
                grantEntry("outbox", decision: "allow"),
                grantEntry("jobs.submit", decision: "allow")
            ]
        )

        installMockRouter(state: state)

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [OutboxMockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        try apiClient.pinServerSPKI(Data(repeating: 1, count: 32).base64EncodedString(), for: state.baseURL)
        let serverStore = ServerStore(inMemoryOnly: true)
        try await serverStore.save(ServerSession(
            serverURL: state.baseURL.absoluteString,
            serverId: state.serverId,
            deviceId: state.deviceId,
            accessToken: "smush_dat_test",
            refreshToken: "smush_drt_test",
            accessTokenExpiresAt: Date().addingTimeInterval(3600),
            trustKeys: [trustKey]
        ))

        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        let broker = CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch, nowProvider: { Date(timeIntervalSince1970: Double(clock.now()) / 1000) })
        let sharedInstance = AppInstance(broker: broker)
        let deviceKey = DeviceKey.ephemeralForTesting()

        let syncService = SyncService(
            apiClient: apiClient,
            serverStore: serverStore,
            releaseCache: releaseCache,
            deviceKey: deviceKey,
            profile: .watch,
            bootTimeout: .seconds(2),
            outboxSender: { item, baseURL, accessToken, key in
                try await OutboxReplayHTTP.send(
                    item: item,
                    baseURL: baseURL,
                    accessToken: accessToken,
                    deviceKey: key,
                    apiClient: apiClient,
                    configuration: config
                )
            },
            nowProvider: { Date(timeIntervalSince1970: Double(clock.now()) / 1000) }
        )

        // 1. Initial sync installs gen 1 and populates pairing on the broker.
        let report1 = try await syncService.syncAll(
            instanceProvider: { _ in sharedInstance },
            activeAppId: { nil }
        )
        XCTAssertEqual(report1.apps.first?.status, .activated(generation: 1))

        let appCtx = CapabilityBroker.AppContext(
            appId: state.appId,
            deviceId: state.deviceId,
            generation: 1,
            grantedCapabilities: ["outbox", "jobs.submit"],
            serverId: state.serverId,
            appUuid: state.appUuid
        )

        // Queue while the grants are live, then flush after they expire without changing the sync payload.
        let expiring = await broker.handle(
            BridgeRequest(requestId: "expiry", method: "outbox.enqueue", args: [
                "operation": "jobs.submit", "payload": ["type": "test", "input": [:]],
                "idempotencyKey": "sync-key-expiry"
            ]), context: appCtx
        )
        XCTAssertTrue(expiring.ok)
        let expiredId = try XCTUnwrap(expiring.result?["id"]?.stringValue)
        clock.set(1_767_225_610_000)
        _ = try await syncService.syncAll(instanceProvider: { _ in sharedInstance }, activeAppId: { nil })
        XCTAssertEqual(state.withLock { $0.jobSubmissions.count }, 0)
        let box = try await broker.configuredOutbox()
        let expiredItem = try await box.items(appId: state.appId).first { $0.id == expiredId }
        XCTAssertEqual(expiredItem?.status, .failed)
        XCTAssertEqual(expiredItem?.lastError, "DENIED")
        clock.set(1_767_225_590_000)
        _ = try await syncService.syncAll(instanceProvider: { _ in sharedInstance }, activeAppId: { nil })

        // 2. Enqueue an outbox item and sync -> delivered over DPoP HTTP replay.
        let enq1 = await broker.handle(
            BridgeRequest(
                requestId: "req-1",
                method: "outbox.enqueue",
                args: [
                    "operation": "jobs.submit",
                    "payload": ["type": "research", "input": ["text": "capture 1"]],
                    "idempotencyKey": "sync-key-0001"
                ]
            ),
            context: appCtx
        )
        XCTAssertTrue(enq1.ok)
        let id1 = try XCTUnwrap(enq1.result?["id"]?.stringValue)

        _ = try await syncService.syncAll(
            instanceProvider: { _ in sharedInstance },
            activeAppId: { nil }
        )
        let submissions = state.withLock { $0.jobSubmissions }
        XCTAssertEqual(submissions.count, 1)
        XCTAssertEqual(submissions[0].path, "/api/v1/apps/\(state.appUuid)/jobs")
        XCTAssertEqual(submissions[0].idempotencyHeader, "sync-key-0001")
        XCTAssertTrue(submissions[0].authHeader?.hasPrefix("DPoP ") == true)
        XCTAssertNotNil(submissions[0].dpopHeader)
        XCTAssertEqual(submissions[0].body["idempotencyKey"]?.stringValue, "sync-key-0001")

        let status1 = await broker.handle(
            BridgeRequest(requestId: "req-s1", method: "outbox.status", args: ["id": .string(id1)]),
            context: appCtx
        )
        XCTAssertEqual(status1.result?["items"]?.arrayValue?.first?["status"]?.stringValue, "delivered")

        // 3. Revoke jobs.submit grant before next sync -> queued item fails with DENIED without replay.
        let enq2 = await broker.handle(
            BridgeRequest(
                requestId: "req-2",
                method: "outbox.enqueue",
                args: [
                    "operation": "jobs.submit",
                    "payload": ["type": "research", "input": ["text": "capture 2"]],
                    "idempotencyKey": "sync-key-0002"
                ]
            ),
            context: appCtx
        )
        let id2 = try XCTUnwrap(enq2.result?["id"]?.stringValue)

        state.withLock {
            $0.syncPayload = DeviceSyncResponse(
                protocolVersion: 1,
                serverId: state.serverId,
                serverTime: "2026-12-03T00:01:00Z",
                trustRoot: [trustKey],
                apps: $0.syncPayload?.apps ?? [],
                grants: [
                    grantEntry("outbox", decision: "allow"),
                    grantEntry("jobs.submit", decision: "deny")
                ]
            )
        }
        _ = try await syncService.syncAll(
            instanceProvider: { _ in sharedInstance },
            activeAppId: { nil }
        )
        XCTAssertEqual(state.withLock { $0.jobSubmissions.count }, 1)
        let status2 = await broker.handle(
            BridgeRequest(requestId: "req-s2", method: "outbox.status", args: ["id": .string(id2)]),
            context: appCtx
        )
        XCTAssertEqual(status2.result?["items"]?.arrayValue?.first?["status"]?.stringValue, "failed")
        XCTAssertEqual(status2.result?["items"]?.arrayValue?.first?["error"]?.stringValue, "DENIED")

        // 4. Re-grant jobs.submit and push generation 2 -> gen-1 queued item becomes blocked (conflict).
        let enq3 = await broker.handle(
            BridgeRequest(
                requestId: "req-3",
                method: "outbox.enqueue",
                args: [
                    "operation": "jobs.submit",
                    "payload": ["type": "research", "input": ["text": "capture 3"]],
                    "idempotencyKey": "sync-key-0003"
                ]
            ),
            context: appCtx
        )
        let id3 = try XCTUnwrap(enq3.result?["id"]?.stringValue)

        state.withLock {
            $0.syncPayload = DeviceSyncResponse(
                protocolVersion: 1,
                serverId: state.serverId,
                serverTime: "2026-12-03T00:02:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: state.appUuid,
                        appId: state.appId,
                        name: "Inbox",
                        isLauncher: false,
                        deployment: DeviceSyncDeployment(sequence: 2, desiredGeneration: 2),
                        release: rel2,
                        objects: [DeviceSyncObject(hash: entryHash, bytes: Int64(entryData.count), kind: "entry")]
                    )
                ],
                grants: [
                    grantEntry("outbox", decision: "allow"),
                    grantEntry("jobs.submit", decision: "allow")
                ]
            )
        }
        let report3 = try await syncService.syncAll(
            instanceProvider: { _ in sharedInstance },
            activeAppId: { nil }
        )
        XCTAssertEqual(report3.apps.first?.status, .activated(generation: 2))
        XCTAssertEqual(state.withLock { $0.jobSubmissions.count }, 1)
        let status3 = await broker.handle(
            BridgeRequest(requestId: "req-s3", method: "outbox.status", args: ["id": .string(id3)]),
            context: appCtx
        )
        XCTAssertEqual(status3.result?["items"]?.arrayValue?.first?["status"]?.stringValue, "blocked")
        XCTAssertEqual(status3.result?["items"]?.arrayValue?.first?["error"]?.stringValue, "generation mismatch")

        sharedInstance.stop()
    }

    func testOutboxReplayContractRoutesIdempotencyKeyAndDPoPNonceRetry() async throws {
        let state = OutboxMockServerState()
        state.replayChallengeNonceOnce = "replay-nonce-1"
        installMockRouter(state: state)

        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [OutboxMockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        try apiClient.pinServerSPKI(Data(repeating: 1, count: 32).base64EncodedString(), for: state.baseURL)
        let deviceKey = DeviceKey.ephemeralForTesting()

        let items: [OutboxItem] = [
            OutboxItem(
                id: "10000000-0000-4000-8000-000000000001",
                appId: state.appId,
                appUuid: state.appUuid,
                serverId: state.serverId,
                deviceId: state.deviceId,
                targetGeneration: 1,
                operation: "jobs.submit",
                payload: #"{"type":"sync","input":{"x":1}}"#,
                idempotencyKey: "idem-jobs-0001",
                createdAtMs: 1_000
            ),
            OutboxItem(
                id: "10000000-0000-4000-8000-000000000002",
                appId: state.appId,
                appUuid: state.appUuid,
                serverId: state.serverId,
                deviceId: state.deviceId,
                targetGeneration: 1,
                operation: "connections.request",
                payload: #"{"alias":"gh","method":"GET","path":"/user"}"#,
                idempotencyKey: "idem-conn-0002",
                createdAtMs: 2_000
            ),
            OutboxItem(
                id: "10000000-0000-4000-8000-000000000003",
                appId: state.appId,
                appUuid: state.appUuid,
                serverId: state.serverId,
                deviceId: state.deviceId,
                targetGeneration: 1,
                operation: "ai.chat",
                payload: #"{"provider":"openai","messages":[{"role":"user","content":"hi"}]}"#,
                idempotencyKey: "idem-chat-0003",
                createdAtMs: 3_000
            ),
            OutboxItem(
                id: "10000000-0000-4000-8000-000000000004",
                appId: state.appId,
                appUuid: state.appUuid,
                serverId: state.serverId,
                deviceId: state.deviceId,
                targetGeneration: 1,
                operation: "backend.request",
                payload: #"{"method":"PUT","path":"/v1/notes","body":{"title":"hello"}}"#,
                idempotencyKey: "idem-back-0004",
                createdAtMs: 4_000
            )
        ]

        for item in items {
            try await OutboxReplayHTTP.send(
                item: item,
                baseURL: state.baseURL,
                accessToken: "smush_dat_test",
                deviceKey: deviceKey,
                apiClient: apiClient
            )
        }

        let recorded = state.withLock { $0.recordedRequests }
        // First item triggers 401 use_dpop_nonce + 1 retry -> 5 total HTTP requests.
        XCTAssertEqual(recorded.count, 5)
        let firstProof = try DPoP.verifyProof(try XCTUnwrap(recorded[0].dpopHeader))
        XCTAssertNil(firstProof.claims.nonce)
        let retriedProof = try DPoP.verifyProof(try XCTUnwrap(recorded[1].dpopHeader))
        XCTAssertEqual(retriedProof.claims.nonce, "replay-nonce-1")

        // Cached nonce is reused on subsequent requests.
        let chatProof = try DPoP.verifyProof(try XCTUnwrap(recorded[3].dpopHeader))
        XCTAssertEqual(chatProof.claims.nonce, "replay-nonce-1")
        XCTAssertEqual(chatProof.claims.htu, "https://outbox-mock.smush.invalid:8443/api/v1/providers/openai/chat")

        XCTAssertEqual(recorded[1].path, "/api/v1/apps/\(state.appUuid)/jobs")
        XCTAssertEqual(recorded[1].idempotencyHeader, "idem-jobs-0001")
        XCTAssertEqual(recorded[2].path, "/api/v1/apps/\(state.appUuid)/connections/gh/request")
        XCTAssertEqual(recorded[2].idempotencyHeader, "idem-conn-0002")
        XCTAssertEqual(recorded[3].path, "/api/v1/providers/openai/chat")
        XCTAssertEqual(recorded[3].query, "app=\(state.appUuid)")
        XCTAssertEqual(recorded[3].idempotencyHeader, "idem-chat-0003")
        XCTAssertEqual(recorded[4].method, "PUT")
        XCTAssertEqual(recorded[4].path, "/api/v1/apps/\(state.appUuid)/backend/v1/notes")
        XCTAssertEqual(recorded[4].idempotencyHeader, "idem-back-0004")

        // Missing appUuid must fail fast without hitting bundle-id URLs.
        let missingUuidItem = OutboxItem(
            id: "10000000-0000-4000-8000-000000000005",
            appId: state.appId,
            appUuid: nil,
            serverId: state.serverId,
            deviceId: state.deviceId,
            targetGeneration: 1,
            operation: "jobs.submit",
            payload: #"{"type":"sync","input":{}}"#,
            idempotencyKey: "idem-missing-uuid",
            createdAtMs: 5_000
        )
        do {
            try await OutboxReplayHTTP.send(
                item: missingUuidItem,
                baseURL: state.baseURL,
                accessToken: "smush_dat_test",
                deviceKey: deviceKey,
                apiClient: apiClient
            )
            XCTFail("Expected missing appUuid error")
        } catch let err as SmushError {
            XCTAssertEqual(err.code, .INVALID_ARGUMENT)
        }
    }

    func testNonRetryable4xxMarksTerminalFailedWithServerCodeWhile5xxRetries() async throws {
        let clock = TestClock(1_000)
        let box = Outbox(store: InMemoryOutboxStore(), nowMs: { clock.now() }, jitter: { 1.0 })
        let perm = try await box.enqueue(
            appId: "app",
            appUuid: "11111111-2222-4333-8444-111111111111",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-400"
        )
        let temp = try await box.enqueue(
            appId: "app",
            appUuid: "11111111-2222-4333-8444-111111111111",
            pairing: defaultPair,
            generation: 1,
            operation: "jobs.submit",
            payload: "{}",
            idempotencyKey: "fake-key-429"
        )

        let sendLog = SendLog()
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in
                sendLog.record(item)
                if item.id == perm.id {
                    throw APIClientError.httpError(
                        statusCode: 400,
                        problem: SmushError(code: .INVALID_ARGUMENT, message: "bad payload", retryable: false)
                    )
                }
                throw APIClientError.httpError(
                    statusCode: 429,
                    problem: SmushError(code: .QUOTA, message: "rate limited", retryable: false)
                )
            }
        )

        let permState = try await box.status(appId: "app", id: perm.id).items.first
        XCTAssertEqual(permState?.status, .failed)
        XCTAssertEqual(permState?.attempts, 1)
        XCTAssertEqual(permState?.lastError, "INVALID_ARGUMENT")

        let tempState = try await box.status(appId: "app", id: temp.id).items.first
        XCTAssertEqual(tempState?.status, .pending)
        XCTAssertEqual(tempState?.attempts, 1)
        XCTAssertEqual(tempState?.lastError, "delivery failed")

        // Next flush after backoff retries 429 item, never 400 item.
        clock.set((tempState?.nextAttemptAtMs ?? 0) + 1)
        _ = try await box.flush(
            pairing: defaultPair,
            generation: { _ in 1 },
            allowed: { _, _ in true },
            send: { item in sendLog.record(item) }
        )
        XCTAssertEqual(sendLog.keys, ["fake-key-400", "fake-key-429", "fake-key-429"])
    }

    @MainActor
    func testLaunchCachedAppHydratesPairingBeforeFirstSync() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-cached-launch-pair-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = OutboxMockServerState()
        let entrySource = try TestResources.loadString(name: "hello", ext: "js")
        let entryData = Data(entrySource.utf8)
        let entryHash = "sha256:" + entryData.sha256Hex()
        state.objects[entryHash] = entryData

        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        let rel1 = try makeSignedRelease(
            appId: state.appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: entryData,
            signer: state.signer
        )
        state.syncPayload = DeviceSyncResponse(
            protocolVersion: 1,
            serverId: state.serverId,
            serverTime: "2026-12-03T00:00:00Z",
            trustRoot: [trustKey],
            apps: [
                DeviceSyncApp(
                    appUuid: state.appUuid,
                    appId: state.appId,
                    name: "Inbox",
                    isLauncher: false,
                    deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1),
                    release: rel1,
                    objects: [DeviceSyncObject(hash: entryHash, bytes: Int64(entryData.count), kind: "entry")]
                )
            ],
            grants: [
                .object(["appId": .string(state.appUuid), "capability": .string("outbox"), "decision": .string("allow")]),
                .object(["appId": .string(state.appUuid), "capability": .string("jobs.submit"), "decision": .string("allow")])
            ]
        )

        installMockRouter(state: state)
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [OutboxMockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        try apiClient.pinServerSPKI(Data(repeating: 1, count: 32).base64EncodedString(), for: state.baseURL)
        let serverStore = ServerStore(inMemoryOnly: true)
        try await serverStore.save(ServerSession(
            serverURL: state.baseURL.absoluteString,
            serverId: state.serverId,
            deviceId: state.deviceId,
            accessToken: "smush_dat_test",
            refreshToken: "smush_drt_test",
            accessTokenExpiresAt: Date().addingTimeInterval(3600),
            trustKeys: [trustKey]
        ))

        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        try await releaseCache.stageAndActivate(
            signedRelease: rel1,
            objects: [entryHash: entryData],
            trustedKeys: [trustKey.keyId: state.signer.publicKey],
            expectedTarget: "watchos",
            sequence: 1,
            appUuid: state.appUuid,
            displayName: "Inbox",
            grantedCapabilities: ["outbox", "jobs.submit"]
        )

        let broker = CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch)
        let controller = SmushHostController(
            profile: .watch,
            broker: broker,
            releaseCache: releaseCache,
            serverStore: serverStore,
            apiClient: apiClient,
            deviceKey: DeviceKey.ephemeralForTesting()
        )

        // Launch cached app BEFORE calling performSync() in this process.
        await controller.launchCachedApp(appId: state.appId)
        let hydratedPairing = await broker.currentOutboxPairing()
        XCTAssertEqual(hydratedPairing, OutboxPairing(serverId: state.serverId, deviceId: state.deviceId))

        // Enqueue offline using an app context without explicit serverId (relies on broker.currentOutboxPairing()).
        let offlineResp = await broker.handle(
            BridgeRequest(
                requestId: "offline-1",
                method: "outbox.enqueue",
                args: [
                    "operation": "jobs.submit",
                    "payload": ["type": "research", "input": ["text": "offline item"]],
                    "idempotencyKey": "offline-key-0001"
                ]
            ),
            context: CapabilityBroker.AppContext(
                appId: state.appId,
                deviceId: state.deviceId,
                generation: 1,
                grantedCapabilities: ["outbox", "jobs.submit"]
            )
        )
        XCTAssertTrue(offlineResp.ok)

        let box = try await broker.configuredOutbox()
        let savedItem = try await box.items(appId: state.appId).first
        XCTAssertEqual(savedItem?.serverId, state.serverId)
        XCTAssertEqual(savedItem?.deviceId, state.deviceId)

        _ = await controller.performSync()
        XCTAssertEqual(state.withLock { $0.jobSubmissions.count }, 1)
        XCTAssertEqual(state.withLock { $0.jobSubmissions.first?.path }, "/api/v1/apps/\(state.appUuid)/jobs")
        controller.activeInstance?.stop()
    }

    // MARK: - Helpers

    private func installMockRouter(state: OutboxMockServerState) {
        OutboxMockRouter.shared.setHandler { request in
            guard let url = request.url else {
                throw URLError(.badURL)
            }
            let path = url.path
            let method = request.httpMethod ?? "GET"
            let bodyData = Self.readBody(from: request)

            func jsonResponse(_ code: Int, _ body: JSONValue) throws -> (HTTPURLResponse, Data) {
                let data = try JSONEncoder().encode(body)
                let resp = HTTPURLResponse(
                    url: url,
                    statusCode: code,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Type": "application/json"]
                )!
                return (resp, data)
            }

            if method == "GET", path == "/api/v1/device/sync" {
                let payload = try XCTUnwrap(state.withLock { $0.syncPayload })
                let data = try JSONEncoder().encode(payload)
                let resp = HTTPURLResponse(
                    url: url,
                    statusCode: 200,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Type": "application/json"]
                )!
                return (resp, data)
            }

            if method == "POST", path == "/api/v1/device/ack" {
                return try jsonResponse(200, ["ok": true])
            }

            if method == "GET", path.hasPrefix("/api/v1/objects/") {
                let rawHash = String(path.dropFirst("/api/v1/objects/".count))
                let hash = rawHash.removingPercentEncoding ?? rawHash
                if let objData = state.withLock({ $0.objects[hash] }) {
                    let resp = HTTPURLResponse(
                        url: url,
                        statusCode: 200,
                        httpVersion: "HTTP/1.1",
                        headerFields: ["Content-Type": "application/octet-stream"]
                    )!
                    return (resp, objData)
                }
                return try jsonResponse(404, ["error": ["code": "NOT_FOUND", "message": "missing object", "retryable": false]])
            }

            let replayNonce = state.withLock { s -> String? in
                let isReplay = path.hasPrefix("/api/v1/apps/") || path.hasPrefix("/api/v1/providers/")
                guard isReplay else { return nil }
                let n = s.replayChallengeNonceOnce
                s.replayChallengeNonceOnce = nil
                return n
            }

            if path.hasPrefix("/api/v1/apps/") || path.hasPrefix("/api/v1/providers/") {
                let idemp = request.value(forHTTPHeaderField: "Idempotency-Key")
                let auth = request.value(forHTTPHeaderField: "Authorization")
                let dpop = request.value(forHTTPHeaderField: "DPoP")
                state.withLock {
                    $0.recordedRequests.append((method, path, url.query, idemp, auth, dpop, bodyData))
                }
                if let replayNonce {
                    let data = try JSONEncoder().encode(JSONValue.object([
                        "error": ["code": "UNAUTHENTICATED", "message": "nonce required", "retryable": false]
                    ]))
                    let resp = HTTPURLResponse(
                        url: url,
                        statusCode: 401,
                        httpVersion: "HTTP/1.1",
                        headerFields: [
                            "Content-Type": "application/json",
                            "DPoP-Nonce": replayNonce,
                            "WWW-Authenticate": "DPoP error=\"use_dpop_nonce\""
                        ]
                    )!
                    return (resp, data)
                }
            }

            if method == "POST", path == "/api/v1/apps/\(state.appUuid)/jobs" {
                let decodedBody = try JSONDecoder().decode(JSONValue.self, from: bodyData)
                let idemp = request.value(forHTTPHeaderField: "Idempotency-Key")
                let auth = request.value(forHTTPHeaderField: "Authorization")
                let dpop = request.value(forHTTPHeaderField: "DPoP")
                state.withLock {
                    $0.jobSubmissions.append((path, idemp, auth, dpop, decodedBody))
                }
                return try jsonResponse(201, ["id": "job-1", "state": "queued"])
            }

            if method == "POST", path == "/api/v1/apps/\(state.appUuid)/connections/gh/request" {
                return try jsonResponse(200, ["status": 200])
            }

            if method == "POST", path == "/api/v1/providers/openai/chat", url.query == "app=\(state.appUuid)" {
                return try jsonResponse(200, ["content": "ok"])
            }

            if path == "/api/v1/apps/\(state.appUuid)/backend/v1/notes" {
                return try jsonResponse(200, ["ok": true])
            }

            return try jsonResponse(404, ["error": ["code": "NOT_FOUND", "message": "unknown route", "retryable": false]])
        }
    }

    private static func readBody(from request: URLRequest) -> Data {
        if let body = request.httpBody {
            return body
        }
        guard let stream = request.httpBodyStream else {
            return Data()
        }
        stream.open()
        defer { stream.close() }
        var data = Data()
        let bufferSize = 4096
        let buffer = UnsafeMutablePointer<UInt8>.allocate(capacity: bufferSize)
        defer { buffer.deallocate() }
        while stream.hasBytesAvailable {
            let read = stream.read(buffer, maxLength: bufferSize)
            if read > 0 {
                data.append(buffer, count: read)
            } else {
                break
            }
        }
        return data
    }

    private func makeSignedRelease(
        appId: String,
        appUuid: String,
        generation: Int,
        entryData: Data,
        signer: Curve25519.Signing.PrivateKey
    ) throws -> SignedRelease {
        let entryHash = "sha256:" + entryData.sha256Hex()
        let manifest = ReleaseManifest(
            appId: appId,
            appUuid: appUuid,
            displayName: "Inbox",
            generation: generation,
            parentGeneration: generation > 1 ? generation - 1 : nil,
            runtimeRange: ">=1.0.0",
            sdkVersion: "1.0.0",
            targets: ["watchos", "ios"],
            entryKind: "script",
            entryObject: entryHash,
            entryBytes: Int64(entryData.count),
            requestedCapabilities: ["outbox", "jobs.submit"],
            createdAt: "2026-12-03T00:00:00Z"
        )
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        let manifestData = try encoder.encode(manifest)
        let sig = try signer.signature(for: manifestData)
        return SignedRelease(
            manifest: String(decoding: manifestData, as: UTF8.self),
            signature: sig.base64EncodedString(),
            keyId: ReleaseVerifier.keyId(for: signer.publicKey),
            alg: "Ed25519"
        )
    }
}

private extension Array {
    func singleOrNil() -> Element? {
        count == 1 ? first : nil
    }
}
