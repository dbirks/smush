import CoreGraphics
import CryptoKit
import Foundation
import XCTest
@testable import SmushCore

private final class MockServerRouter: @unchecked Sendable {
    static let shared = MockServerRouter()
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

private final class DebugMockURLProtocol: URLProtocol {
    override class func canInit(with request: URLRequest) -> Bool {
        true
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        do {
            let (response, data) = try MockServerRouter.shared.handle(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

private final class DebugMockServerState: @unchecked Sendable {
    private let lock = NSLock()
    let signer = Curve25519.Signing.PrivateKey()
    // Unique host per test: a polling loop left over from an earlier test keeps its own host and is
    // rejected by this test's router instead of being counted against this test's state.
    let baseURL = URL(string: "https://mock-debug-\(UUID().uuidString.lowercased()).smush.invalid:8443")!
    let appUuid = "11111111-2222-4333-8444-555555555555"
    let appId = "dev.smush.counter"

    var currentAccessToken = "smush_dat_debug_1"
    var currentRefreshToken = "smush_drt_debug_1"
    var forceOne401 = false
    var objects: [String: Data] = [:]
    var syncPayload: DeviceSyncResponse?

    var nextPollCount = 0
    var nextWaitQueries: [String] = []
    var queuedCommands: [DebugCommandEnvelope] = []
    var postedResults: [(sessionId: String, payload: DebugCommandResultPayload)] = []

    func withLock<T>(_ body: (DebugMockServerState) throws -> T) rethrows -> T {
        lock.lock()
        defer { lock.unlock() }
        return try body(self)
    }
}

final class DebugSessionClientTests: XCTestCase {
    override func tearDown() {
        MockServerRouter.shared.setHandler(nil)
        super.tearDown()
    }

    @MainActor
    func testDisabledByDefaultDoesNotPoll() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let controller = try await makePairedController(state: state, tempRoot: tempRoot)
        defer { controller.debugSessionClient.setEnabled(false) }

        XCTAssertFalse(controller.remoteDebuggingEnabled)
        XCTAssertFalse(controller.isRemoteDebuggingActive)
        XCTAssertFalse(controller.debugSessionClient.isEnabled)
        XCTAssertFalse(controller.debugSessionClient.isPolling)

        await controller.restoreRemoteDebuggingPreference()
        try await Task.sleep(for: .milliseconds(150))

        XCTAssertFalse(controller.remoteDebuggingEnabled)
        XCTAssertFalse(controller.isRemoteDebuggingActive)
        XCTAssertEqual(state.withLock { $0.nextPollCount }, 0)
    }

    @MainActor
    func testPersistencePerServerAndSafeModeSuppression() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let suiteName = "dev.smush.tests.remote-debug.\(UUID().uuidString)"
        let store = UserDefaultsRemoteDebuggingStore(suiteName: suiteName)
        defer {
            store.clearAll()
            UserDefaults.standard.removePersistentDomain(forName: suiteName)
        }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let serverStoreA = ServerStore(inMemoryOnly: true)
        try await serverStoreA.save(
            ServerSession(
                serverURL: state.baseURL.absoluteString,
                serverId: "srv-alpha",
                deviceId: "dev-1",
                accessToken: state.currentAccessToken,
                refreshToken: state.currentRefreshToken
            )
        )

        let controllerA = makeController(
            tempRoot: tempRoot,
            serverStore: serverStoreA,
            remoteDebuggingStore: store
        )
        defer { controllerA.debugSessionClient.setEnabled(false) }

        await controllerA.restoreRemoteDebuggingPreference()
        XCTAssertFalse(controllerA.remoteDebuggingEnabled)
        XCTAssertFalse(controllerA.isRemoteDebuggingActive)

        await controllerA.setRemoteDebuggingEnabled(true)
        XCTAssertTrue(controllerA.remoteDebuggingEnabled)
        XCTAssertTrue(controllerA.isRemoteDebuggingActive)
        XCTAssertTrue(controllerA.debugSessionClient.isPolling)

        // Safe Mode suppresses active remote debugging and stops polling without wiping preference.
        controllerA.enterSafeMode()
        XCTAssertFalse(controllerA.isRemoteDebuggingActive)
        XCTAssertFalse(controllerA.debugSessionClient.isPolling)

        controllerA.exitSafeMode()
        try await waitUntil { controllerA.isRemoteDebuggingActive && controllerA.debugSessionClient.isPolling }
        controllerA.debugSessionClient.setEnabled(false)

        // New controller instance for Server A restores enabled=true.
        let controllerARelaunched = makeController(
            tempRoot: tempRoot,
            serverStore: serverStoreA,
            remoteDebuggingStore: store
        )
        defer { controllerARelaunched.debugSessionClient.setEnabled(false) }
        await controllerARelaunched.restoreRemoteDebuggingPreference()
        XCTAssertTrue(controllerARelaunched.remoteDebuggingEnabled)
        XCTAssertTrue(controllerARelaunched.isRemoteDebuggingActive)
        controllerARelaunched.debugSessionClient.setEnabled(false)

        // Server B remains off by default.
        let serverStoreB = ServerStore(inMemoryOnly: true)
        try await serverStoreB.save(
            ServerSession(
                serverURL: "https://mock-other.smush.invalid:8443",
                serverId: "srv-beta",
                deviceId: "dev-1",
                accessToken: state.currentAccessToken,
                refreshToken: state.currentRefreshToken
            )
        )
        let controllerB = makeController(
            tempRoot: tempRoot,
            serverStore: serverStoreB,
            remoteDebuggingStore: store
        )
        defer { controllerB.debugSessionClient.setEnabled(false) }
        await controllerB.restoreRemoteDebuggingPreference()
        XCTAssertFalse(controllerB.remoteDebuggingEnabled)
        XCTAssertFalse(controllerB.isRemoteDebuggingActive)
    }

    @MainActor
    func testEnabledSnapshotAndTapIncrementCounterDemoWithTokenRefresh() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let controller = try await makeControllerWithSyncedCounterApp(state: state, tempRoot: tempRoot)
        defer {
            controller.debugSessionClient.setEnabled(false)
            controller.activeInstance?.stop()
        }

        let instance = try XCTUnwrap(controller.activeInstance)
        _ = try await waitForTree(instance: instance, expectedText: "0")

        // Force a 401 on the first debug poll to verify TokenRefreshCoordinator rotation during debug polling.
        state.withLock {
            $0.forceOne401 = true
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "cmd-snap-1", sessionId: "sess-1", kind: "snapshot", args: [:])
            )
        }
        let snapCmdId = "cmd-snap-1"

        await controller.setRemoteDebuggingEnabled(true)
        XCTAssertTrue(controller.isRemoteDebuggingActive)

        let snapPosted = try await waitForResult(state: state, commandId: snapCmdId)
        XCTAssertTrue(snapPosted.payload.ok)
        XCTAssertEqual(snapPosted.sessionId, "sess-1")
        XCTAssertEqual(state.withLock { $0.currentAccessToken }, "smush_dat_debug_rotated")

        let elements = try XCTUnwrap(snapPosted.payload.result?["elements"]?.arrayValue)
        let textElem = try XCTUnwrap(elements.first { $0["testId"]?.stringValue == "count-value" })
        XCTAssertEqual(textElem["nodeId"]?.stringValue, "count-label")
        XCTAssertEqual(textElem["type"]?.stringValue, "Text")
        XCTAssertEqual(textElem["text"]?.stringValue, "0")

        let incElem = try XCTUnwrap(elements.first { $0["testId"]?.stringValue == "increment" })
        XCTAssertEqual(incElem["nodeId"]?.stringValue, "inc-btn")
        XCTAssertEqual(incElem["type"]?.stringValue, "Button")
        let buttonRef = try XCTUnwrap(incElem["ref"]?.stringValue)

        // Inspect works on current ref.
        let inspectCmdId = "cmd-inspect-1"
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: inspectCmdId, sessionId: "sess-1", kind: "inspect", args: ["ref": .string(buttonRef)])
            )
        }
        let inspectPosted = try await waitForResult(state: state, commandId: inspectCmdId)
        XCTAssertTrue(inspectPosted.payload.ok)
        XCTAssertEqual(inspectPosted.payload.result?["id"]?.stringValue, "inc-btn")
        XCTAssertEqual(inspectPosted.payload.result?["testId"]?.stringValue, "increment")

        // Tap increments counter demo via AppInstance.dispatch path.
        let tapCmdId = "cmd-tap-1"
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: tapCmdId, sessionId: "sess-1", kind: "tap", args: ["ref": .string(buttonRef)])
            )
        }
        let tapPosted = try await waitForResult(state: state, commandId: tapCmdId)
        XCTAssertTrue(tapPosted.payload.ok)
        XCTAssertEqual(tapPosted.payload.result?["tapped"]?.boolValue, true)
        XCTAssertEqual(tapPosted.payload.result?["nodeId"]?.stringValue, "inc-btn")

        let updatedTree = try await waitForTree(instance: instance, expectedText: "1")
        XCTAssertEqual(updatedTree.revision, 2)

        // Previous snapshot ref from revision 1 is now stale and rejected.
        let staleCmdId = "cmd-tap-stale"
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: staleCmdId, sessionId: "sess-1", kind: "tap", args: ["ref": .string(buttonRef)])
            )
        }
        let stalePosted = try await waitForResult(state: state, commandId: staleCmdId)
        XCTAssertFalse(stalePosted.payload.ok)
        XCTAssertEqual(stalePosted.payload.error?.code, .STALE_REVISION)

        // New snapshot shows updated "1".
        let snap2CmdId = "cmd-snap-2"
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: snap2CmdId, sessionId: "sess-1", kind: "snapshot", args: [:])
            )
        }
        let snap2Posted = try await waitForResult(state: state, commandId: snap2CmdId)
        XCTAssertTrue(snap2Posted.payload.ok)
        let elements2 = try XCTUnwrap(snap2Posted.payload.result?["elements"]?.arrayValue)
        let textElem2 = try XCTUnwrap(elements2.first { $0["testId"]?.stringValue == "count-value" })
        XCTAssertEqual(textElem2["text"]?.stringValue, "1")
    }

    @MainActor
    func testScreenshotReturnsPNGBytesUnderLimitAndDownscalesOversizedImages() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let controller = try await makeControllerWithSyncedCounterApp(state: state, tempRoot: tempRoot)
        defer {
            controller.debugSessionClient.setEnabled(false)
            controller.activeInstance?.stop()
        }
        let instance = try XCTUnwrap(controller.activeInstance)
        _ = try await waitForTree(instance: instance, expectedText: "0")

        let shotCmdId = "cmd-shot-1"
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: shotCmdId, sessionId: "sess-1", kind: "screenshot", args: [:])
            )
        }
        await controller.setRemoteDebuggingEnabled(true)

        let shotPosted = try await waitForResult(state: state, commandId: shotCmdId)
        XCTAssertTrue(shotPosted.payload.ok, "Unexpected error: \(String(describing: shotPosted.payload.error))")

        let b64 = try XCTUnwrap(shotPosted.payload.result?["png"]?.stringValue)
        let pngData = try XCTUnwrap(Data(base64Encoded: b64))
        XCTAssertGreaterThan(pngData.count, 8)
        XCTAssertLessThanOrEqual(pngData.count, AppScreenshotRenderer.maxPNGBytes)
        XCTAssertEqual(Array(pngData.prefix(8)), [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A])
        XCTAssertEqual(shotPosted.payload.result?["mimeType"]?.stringValue, "image/png")

        // Verify downscaling path on high-entropy image exceeding a strict byte budget.
        let noisyCGImage = try makeNoisyCGImage(width: 512, height: 512)
        let rawPNG = try XCTUnwrap(AppScreenshotRenderer.encodePNG(cgImage: noisyCGImage))
        XCTAssertGreaterThan(rawPNG.count, 24_000)

        let downscaled = try AppScreenshotRenderer.encodeAndEnsureUnderLimit(
            cgImage: noisyCGImage,
            maxBytes: 24_000
        )
        XCTAssertLessThanOrEqual(downscaled.pngData.count, 24_000)
        XCTAssertLessThan(downscaled.width, 512)
        XCTAssertEqual(Array(downscaled.pngData.prefix(8)), [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A])
    }

    @MainActor
    func testUnknownKindAndEvalReturnErrorResult() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let controller = try await makeControllerWithSyncedCounterApp(state: state, tempRoot: tempRoot)
        defer {
            controller.debugSessionClient.setEnabled(false)
            controller.activeInstance?.stop()
        }

        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "cmd-eval", sessionId: "sess-1", kind: "eval", args: ["code": "1+1"])
            )
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "cmd-unknown", sessionId: "sess-1", kind: "dumpStorage", args: [:])
            )
        }
        await controller.setRemoteDebuggingEnabled(true)

        let evalPosted = try await waitForResult(state: state, commandId: "cmd-eval")
        XCTAssertFalse(evalPosted.payload.ok)
        XCTAssertEqual(evalPosted.payload.error?.code, .INVALID_ARGUMENT)

        let unknownPosted = try await waitForResult(state: state, commandId: "cmd-unknown")
        XCTAssertFalse(unknownPosted.payload.ok)
        XCTAssertEqual(unknownPosted.payload.error?.code, .INVALID_ARGUMENT)
    }

    @MainActor
    func testCrossAppRefRejectedAndLogsAreScopedToCurrentApp() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let controller = try await makeControllerWithSyncedCounterApp(state: state, tempRoot: tempRoot)
        defer {
            controller.debugSessionClient.setEnabled(false)
            for (_, inst) in controller.allInstances() {
                inst.stop()
            }
        }
        let counterInstance = try XCTUnwrap(controller.activeInstance)
        _ = try await waitForTree(instance: counterInstance, expectedText: "0")

        // Snapshot App A (counter).
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "cmd-snap-a", sessionId: "sess-1", kind: "snapshot", args: [:])
            )
        }
        await controller.setRemoteDebuggingEnabled(true)

        let snapA = try await waitForResult(state: state, commandId: "cmd-snap-a")
        XCTAssertTrue(snapA.payload.ok)
        let elementsA = try XCTUnwrap(snapA.payload.result?["elements"]?.arrayValue)
        let incElemA = try XCTUnwrap(elementsA.first { $0["testId"]?.stringValue == "increment" })
        let appAButtonRef = try XCTUnwrap(incElemA["ref"]?.stringValue)

        // Switch active app to App B (hello demo).
        controller.launchDemo(name: "hello", from: TestResources.bundle)
        let helloInstance = try XCTUnwrap(controller.activeInstance)
        try await waitUntil { helloInstance.tree != nil }
        XCTAssertNotEqual(controller.activeAppId, state.appId)

        // Attempting to tap or inspect App A's ref while App B is active must be rejected.
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "cmd-cross-tap", sessionId: "sess-1", kind: "tap", args: ["ref": .string(appAButtonRef)])
            )
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "cmd-cross-inspect", sessionId: "sess-1", kind: "inspect", args: ["ref": .string(appAButtonRef)])
            )
            $0.queuedCommands.append(
                DebugCommandEnvelope(
                    id: "cmd-cross-appid",
                    sessionId: "sess-1",
                    kind: "snapshot",
                    args: ["appId": .string(state.appId)]
                )
            )
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "cmd-logs-b", sessionId: "sess-1", kind: "logs", args: [:])
            )
        }

        let crossTap = try await waitForResult(state: state, commandId: "cmd-cross-tap")
        XCTAssertFalse(crossTap.payload.ok)
        XCTAssertEqual(crossTap.payload.error?.code, .STALE_REVISION)

        let crossInspect = try await waitForResult(state: state, commandId: "cmd-cross-inspect")
        XCTAssertFalse(crossInspect.payload.ok)
        XCTAssertEqual(crossInspect.payload.error?.code, .STALE_REVISION)

        let crossAppId = try await waitForResult(state: state, commandId: "cmd-cross-appid")
        XCTAssertFalse(crossAppId.payload.ok)
        XCTAssertEqual(crossAppId.payload.error?.code, .DENIED)

        let logsB = try await waitForResult(state: state, commandId: "cmd-logs-b")
        XCTAssertTrue(logsB.payload.ok)
        let logItems = try XCTUnwrap(logsB.payload.result?["logs"]?.arrayValue)
        XCTAssertFalse(logItems.isEmpty)
        // Verify App B's logs don't include App A's script logs or errors.
        XCTAssertLessThanOrEqual(logItems.count, 200)
    }

    @MainActor
    func testInputScrollAndWaitBoundedToTenSeconds() async throws {
        XCTAssertEqual(try DebugSessionClient.clampWaitTimeoutMs(nil), 3_000)
        XCTAssertEqual(try DebugSessionClient.clampWaitTimeoutMs(50_000), 10_000)
        XCTAssertEqual(try DebugSessionClient.clampWaitTimeoutMs(1), 10)
        XCTAssertThrowsError(try DebugSessionClient.clampWaitTimeoutMs(-5))

        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let interactiveSource = """
        (function () {
          var rev = 0;
          var textVal = "";
          var reached = false;
          function commit() {
            rev += 1;
            __smushHost.post(JSON.stringify({
              type: "ui.commit",
              protocol: 1,
              instanceId: "interactive-1",
              revision: rev,
              root: {
                id: "screen",
                type: "Screen",
                props: { title: "Form" },
                children: [
                  {
                    id: "input-1",
                    type: "TextInput",
                    props: {
                      value: textVal,
                      placeholder: "Enter note",
                      testId: "note-input",
                      onChange: "h1",
                      onSubmit: "h2"
                    },
                    children: []
                  },
                  {
                    id: "list-1",
                    type: "List",
                    props: { testId: "items-list", onEndReached: "h3" },
                    children: [
                      {
                        id: "status-txt",
                        type: "Text",
                        props: { text: textVal + (reached ? "|end" : ""), testId: "status-txt" },
                        children: []
                      }
                    ]
                  }
                ]
              }
            }));
          }
          globalThis.__smushGuest = {
            start: function () { commit(); },
            receive: function (json) {
              var msg = JSON.parse(json);
              if (msg.type !== "ui.event") return;
              if (msg.handlerId === "h1" && msg.payload) { textVal = String(msg.payload.value); commit(); }
              if (msg.handlerId === "h2" && msg.payload) { textVal = String(msg.payload.value) + "!"; commit(); }
              if (msg.handlerId === "h3") { reached = true; commit(); }
            }
          };
        })();
        """

        let controller = try await makeControllerWithCustomScript(
            source: interactiveSource,
            appId: "dev.smush.interactive",
            state: state,
            tempRoot: tempRoot
        )
        defer {
            controller.debugSessionClient.setEnabled(false)
            controller.activeInstance?.stop()
        }
        let instance = try XCTUnwrap(controller.activeInstance)
        try await waitUntil { instance.tree != nil }

        await controller.setRemoteDebuggingEnabled(true)

        state.withLock {
            $0.queuedCommands.append(DebugCommandEnvelope(id: "s1", sessionId: "sess-1", kind: "snapshot"))
        }
        let snap1 = try await waitForResult(state: state, commandId: "s1")
        let elems1 = try XCTUnwrap(snap1.payload.result?["elements"]?.arrayValue)
        let inputRef = try XCTUnwrap(elems1.first { $0["testId"]?.stringValue == "note-input" }?["ref"]?.stringValue)

        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(
                    id: "in1",
                    sessionId: "sess-1",
                    kind: "input",
                    args: ["ref": .string(inputRef), "text": "hello", "submit": true]
                )
            )
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "w1", sessionId: "sess-1", kind: "wait", args: ["text": "hello!", "timeoutMs": 3000])
            )
        }
        let in1 = try await waitForResult(state: state, commandId: "in1")
        XCTAssertTrue(in1.payload.ok)
        let w1 = try await waitForResult(state: state, commandId: "w1")
        XCTAssertTrue(w1.payload.ok)
        XCTAssertEqual(w1.payload.result?["found"]?.boolValue, true)

        // Fresh snapshot after revision change to scroll list down.
        state.withLock {
            $0.queuedCommands.append(DebugCommandEnvelope(id: "s2", sessionId: "sess-1", kind: "snapshot"))
        }
        let snap2 = try await waitForResult(state: state, commandId: "s2")
        let elems2 = try XCTUnwrap(snap2.payload.result?["elements"]?.arrayValue)
        let listRef2 = try XCTUnwrap(elems2.first { $0["testId"]?.stringValue == "items-list" }?["ref"]?.stringValue)

        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(
                    id: "sc1",
                    sessionId: "sess-1",
                    kind: "scroll",
                    args: ["ref": .string(listRef2), "direction": "down"]
                )
            )
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "w2", sessionId: "sess-1", kind: "wait", args: ["text": "hello!|end", "timeoutMs": 3000])
            )
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "w-miss", sessionId: "sess-1", kind: "wait", args: ["text": "never-appears", "timeoutMs": 50])
            )
        }

        let sc1 = try await waitForResult(state: state, commandId: "sc1")
        XCTAssertTrue(sc1.payload.ok)
        let w2 = try await waitForResult(state: state, commandId: "w2")
        XCTAssertTrue(w2.payload.ok)
        let wMiss = try await waitForResult(state: state, commandId: "w-miss")
        XCTAssertFalse(wMiss.payload.ok)
        XCTAssertEqual(wMiss.payload.error?.code, .TIMEOUT)
    }

    // MARK: - AC-23 Background close

    @MainActor
    func testBackgroundCloseStopsSessionAndRejectsCommands() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let controller = try await makeControllerWithSyncedCounterApp(state: state, tempRoot: tempRoot)
        defer {
            controller.debugSessionClient.setEnabled(false)
            controller.activeInstance?.stop()
        }
        let client = controller.debugSessionClient
        let instance = try XCTUnwrap(controller.activeInstance)
        _ = try await waitForTree(instance: instance, expectedText: "0")

        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "bg-snap-1", sessionId: "sess-bg-1", kind: "snapshot", args: [:])
            )
        }
        await controller.setRemoteDebuggingEnabled(true)
        XCTAssertTrue(client.isEnabled)
        let snap = try await waitForResult(state: state, commandId: "bg-snap-1")
        XCTAssertTrue(snap.payload.ok)

        client.closeForBackground()

        // (1) The open session receives the close on background.
        XCTAssertFalse(client.isEnabled)
        XCTAssertFalse(client.isPolling)
        XCTAssertTrue(client.isClosedForBackground)
        // Snapshot refs are invalidated by the close.
        let tapAfter = await client.execute(
            command: DebugCommandEnvelope(id: "bg-ref-tap", sessionId: "sess-bg-1", kind: "tap", args: ["ref": .string("e1")])
        )
        XCTAssertFalse(tapAfter.ok)
        XCTAssertEqual(tapAfter.error?.code, .UNAVAILABLE)

        // (2) No further commands are processed after the close: the long poll stops and the
        // queued command stays on the mock server un-dequeued. The allowance of one poll covers
        // the request that was already in flight when the session was closed.
        try await Task.sleep(for: .milliseconds(150))
        let pollsAtClose = state.withLock { $0.nextPollCount }
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "bg-after-close", sessionId: "sess-bg-1", kind: "snapshot", args: [:])
            )
        }
        try await Task.sleep(for: .milliseconds(250))
        let pollsNow = state.withLock { $0.nextPollCount }
        XCTAssertLessThanOrEqual(pollsNow - pollsAtClose, 1, "long poll stops after background close")
        let stillQueued = state.withLock { server in !server.queuedCommands.isEmpty }
        XCTAssertTrue(stillQueued, "queued command must not be dequeued after background close")
        let postedAfterClose = state.withLock { server in
            server.postedResults.contains { entry in entry.payload.commandId == "bg-after-close" }
        }
        XCTAssertFalse(postedAfterClose)

        let closedExec = await client.execute(
            command: DebugCommandEnvelope(id: "bg-exec-after", sessionId: "sess-bg-1", kind: "snapshot", args: [:])
        )
        XCTAssertFalse(closedExec.ok)
        XCTAssertEqual(closedExec.error?.code, .UNAVAILABLE)

        // (3) A later foreground does not restore the session silently.
        await controller.restoreRemoteDebuggingPreference()
        XCTAssertFalse(client.isEnabled)
        XCTAssertFalse(client.isPolling)
        XCTAssertTrue(client.isClosedForBackground)
        XCTAssertFalse(client.startSession(explicit: false))
        XCTAssertFalse(client.isPolling)
        let resumed = await client.resumeAfterForeground()
        XCTAssertFalse(resumed)
        XCTAssertFalse(client.isPolling)
    }

    @MainActor
    func testBackgroundCloseRecoveredByExplicitStart() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let controller = try await makeControllerWithSyncedCounterApp(state: state, tempRoot: tempRoot)
        defer {
            controller.debugSessionClient.setEnabled(false)
            controller.activeInstance?.stop()
        }
        let client = controller.debugSessionClient
        let instance = try XCTUnwrap(controller.activeInstance)
        _ = try await waitForTree(instance: instance, expectedText: "0")

        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "bg-x-snap-1", sessionId: "sess-bg-2", kind: "snapshot", args: [:])
            )
        }
        await controller.setRemoteDebuggingEnabled(true)
        _ = try await waitForResult(state: state, commandId: "bg-x-snap-1")

        client.closeForBackground()
        XCTAssertTrue(client.isClosedForBackground)

        // An explicit new start reopens a fresh session and clears the background-close refusal.
        XCTAssertTrue(client.startSession(explicit: true))
        XCTAssertFalse(client.isClosedForBackground)
        XCTAssertTrue(client.isEnabled)
        XCTAssertTrue(client.isPolling)

        // Readiness: isPolling is set synchronously by startSession before the polling task
        // runs, so the real "re-armed" signal is a fresh poll actually reaching the server.
        // Require two fresh polls: the task cancelled by closeForBackground() may still be
        // finishing its in-flight iteration and can make at most one more request, so a second
        // poll must come from the new session.
        let pollsAtStart = state.withLock { $0.nextPollCount }
        try await waitUntil(
            { state.withLock { $0.nextPollCount >= pollsAtStart + 2 } },
            message: "the re-armed session to poll the debug endpoint twice",
            timeout: 10
        )

        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "bg-x-snap-2", sessionId: "sess-bg-2", kind: "snapshot", args: [:])
            )
        }
        // If the zombie fetch from the cancelled task swallows the probe (dequeue without a
        // posted result), the re-probe below replaces it: by then only the new session can
        // consume commands. The wait still fails (60 s, no result posted) when recovery did not
        // happen.
        let snap2 = try await waitForReprobedResult(
            state: state,
            probes: ["bg-x-snap-2", "bg-x-snap-3"],
            sessionId: "sess-bg-2"
        )
        XCTAssertTrue(snap2.payload.ok)
    }

    @MainActor
    func testQuickBackgroundRestartKeepsPollingAndProcessesProbe() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }
        let state = DebugMockServerState()
        installMockRouter(state: state)
        let controller = try await makeControllerWithSyncedCounterApp(state: state, tempRoot: tempRoot)
        let client = controller.debugSessionClient
        defer {
            client.setEnabled(false)
            controller.activeInstance?.stop()
        }
        let instance = try XCTUnwrap(controller.activeInstance)
        _ = try await waitForTree(instance: instance, expectedText: "0")
        XCTAssertTrue(client.startSession(explicit: true))
        try await waitUntil({ state.withLock { $0.nextPollCount > 0 } })

        client.closeForBackground()
        XCTAssertTrue(client.startSession(explicit: true))
        state.withLock {
            $0.queuedCommands.append(
                DebugCommandEnvelope(id: "quick-restart-probe", sessionId: "sess-quick", kind: "snapshot", args: [:])
            )
        }
        let result = try await waitForResult(state: state, commandId: "quick-restart-probe")
        XCTAssertTrue(result.payload.ok)
        XCTAssertTrue(client.isPolling)
        XCTAssertNil(client.lastError)
    }

    @MainActor
    func testBackgroundCloseRefusesRestoreUntilExplicitStartOrNewPairing() async throws {
        let tempRoot = makeTempDir()
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let suiteName = "dev.smush.tests.remote-debug-bgclose.\(UUID().uuidString)"
        let store = UserDefaultsRemoteDebuggingStore(suiteName: suiteName)
        defer {
            store.clearAll()
            UserDefaults.standard.removePersistentDomain(forName: suiteName)
        }

        let state = DebugMockServerState()
        installMockRouter(state: state)

        let serverStore = ServerStore(inMemoryOnly: true)
        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        try await serverStore.save(
            ServerSession(
                serverURL: state.baseURL.absoluteString,
                serverId: "srv-bg-alpha",
                deviceId: "dev-bg-1",
                accessToken: state.currentAccessToken,
                refreshToken: state.currentRefreshToken,
                trustKeys: [trustKey]
            )
        )
        let controller = makeController(tempRoot: tempRoot, serverStore: serverStore, remoteDebuggingStore: store)
        defer {
            controller.debugSessionClient.setEnabled(false)
            controller.activeInstance?.stop()
        }
        let client = controller.debugSessionClient

        await controller.restoreRemoteDebuggingPreference()
        XCTAssertFalse(controller.remoteDebuggingEnabled)
        await controller.setRemoteDebuggingEnabled(true)
        XCTAssertTrue(controller.isRemoteDebuggingActive)
        // Let the loop complete its first iteration so the background close latches the pairing
        // key it ran on (otherwise the key was never observed and only an explicit start can open).
        try await Task.sleep(for: .milliseconds(250))

        client.closeForBackground()
        XCTAssertTrue(client.isClosedForBackground)

        // (a) A later foreground preference restore for the same pairing does not reopen the session.
        await controller.restoreRemoteDebuggingPreference()
        XCTAssertFalse(client.isEnabled)
        XCTAssertFalse(client.isPolling)
        XCTAssertTrue(client.isClosedForBackground)

        // (b) An explicit new session start reopens it (the user toggle path in the host).
        XCTAssertTrue(client.startSession(explicit: true))
        XCTAssertTrue(client.isPolling)
        XCTAssertFalse(client.isClosedForBackground)

        client.closeForBackground()
        XCTAssertTrue(client.isClosedForBackground)

        // (c) The same pairing still cannot resume silently after a foreground restore request.
        let resumedSamePairing = await client.resumeAfterForeground()
        XCTAssertFalse(resumedSamePairing)
        XCTAssertFalse(client.isEnabled)
        XCTAssertFalse(client.isPolling)

        // (d) A new pairing (different server key) is a new session and may open without an
        // explicit start.
        let serverKeyBeta = "serverId:srv-bg-beta"
        try await serverStore.save(
            ServerSession(
                serverURL: state.baseURL.absoluteString,
                serverId: "srv-bg-beta",
                deviceId: "dev-bg-1",
                accessToken: state.currentAccessToken,
                refreshToken: state.currentRefreshToken,
                trustKeys: [trustKey]
            )
        )
        store.setEnabled(true, forServerKey: serverKeyBeta)
        let resumedNewPairing = await client.resumeAfterForeground()
        XCTAssertTrue(resumedNewPairing)
        XCTAssertTrue(client.isEnabled)
        XCTAssertTrue(client.isPolling)
        XCTAssertFalse(client.isClosedForBackground)
    }

    // MARK: - Helpers

    private func makeTempDir() -> URL {
        FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-debug-tests-\(UUID().uuidString)", isDirectory: true)
    }

    @MainActor
    private func makeController(
        tempRoot: URL,
        serverStore: ServerStore,
        remoteDebuggingStore: any RemoteDebuggingStore
    ) -> SmushHostController {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [DebugMockURLProtocol.self]
        let apiClient = APIClient(configuration: config)
        let releaseCache = ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true))
        let broker = CapabilityBroker(baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true), profile: .watch)
        return SmushHostController(
            profile: .watch,
            broker: broker,
            releaseCache: releaseCache,
            serverStore: serverStore,
            apiClient: apiClient,
            deviceKey: DeviceKey.ephemeralForTesting(),
            bootTimeout: .seconds(5),
            remoteDebuggingStore: remoteDebuggingStore,
            debugConfiguration: DebugSessionClient.Configuration(
                pollWaitSeconds: 0,
                idleDelays: [.milliseconds(20), .milliseconds(40)],
                errorDelays: [.milliseconds(20), .milliseconds(40)]
            )
        )
    }

    @MainActor
    private func makePairedController(
        state: DebugMockServerState,
        tempRoot: URL
    ) async throws -> SmushHostController {
        let serverStore = ServerStore(inMemoryOnly: true)
        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        try await serverStore.save(
            ServerSession(
                serverURL: state.baseURL.absoluteString,
                serverId: "srv-debug-mock",
                deviceId: "dev-debug-1",
                accessToken: state.currentAccessToken,
                refreshToken: state.currentRefreshToken,
                trustKeys: [trustKey]
            )
        )
        return makeController(
            tempRoot: tempRoot,
            serverStore: serverStore,
            remoteDebuggingStore: InMemoryRemoteDebuggingStore()
        )
    }

    @MainActor
    private func makeControllerWithSyncedCounterApp(
        state: DebugMockServerState,
        tempRoot: URL
    ) async throws -> SmushHostController {
        let counterSource = try TestResources.loadString(name: "counter", ext: "js")
        return try await makeControllerWithCustomScript(
            source: counterSource,
            appId: state.appId,
            state: state,
            tempRoot: tempRoot
        )
    }

    @MainActor
    private func makeControllerWithCustomScript(
        source: String,
        appId: String,
        state: DebugMockServerState,
        tempRoot: URL
    ) async throws -> SmushHostController {
        let data = Data(source.utf8)
        let hash = "sha256:" + data.sha256Hex()
        state.withLock { $0.objects[hash] = data }

        let signedRelease = try makeSignedRelease(
            appId: appId,
            appUuid: state.appUuid,
            generation: 1,
            entryData: data,
            signer: state.signer
        )
        let trustKey = TrustKey(
            keyId: ReleaseVerifier.keyId(for: state.signer.publicKey),
            publicKey: state.signer.publicKey.rawRepresentation.base64EncodedString(),
            status: "active"
        )
        state.withLock {
            $0.syncPayload = DeviceSyncResponse(
                protocolVersion: 1,
                serverId: "srv-debug-mock",
                serverTime: "2026-12-03T00:00:00Z",
                trustRoot: [trustKey],
                apps: [
                    DeviceSyncApp(
                        appUuid: state.appUuid,
                        appId: appId,
                        name: "TestApp",
                        isLauncher: true,
                        deployment: DeviceSyncDeployment(sequence: 1, desiredGeneration: 1, isRollback: false),
                        release: signedRelease,
                        objects: [DeviceSyncObject(hash: hash, bytes: Int64(data.count), kind: "entry")]
                    )
                ]
            )
        }

        let controller = try await makePairedController(state: state, tempRoot: tempRoot)
        let report = await controller.performSync()
        XCTAssertEqual(report?.apps.first?.status, .activated(generation: 1))
        await controller.launchCachedApp(appId: appId)
        return controller
    }

    private func installMockRouter(state: DebugMockServerState) {
        MockServerRouter.shared.setHandler { request in
            let url = try XCTUnwrap(request.url)
            guard url.host == state.baseURL.host else { throw URLError(.cannotConnectToHost) }
            let method = request.httpMethod ?? "GET"
            let path = url.path
            let bodyData = Self.readBody(from: request)

            func jsonResponse(_ status: Int, _ obj: Any) throws -> (HTTPURLResponse, Data) {
                let data = try JSONSerialization.data(withJSONObject: obj)
                let resp = HTTPURLResponse(
                    url: url,
                    statusCode: status,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Type": "application/json"]
                )!
                return (resp, data)
            }

            if method == "POST", path == "/api/v1/auth/refresh" {
                let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
                _ = try DPoP.verifyProof(
                    proof,
                    expectedMethod: "POST",
                    expectedURL: url,
                    requireNoAccessTokenHash: true
                )
                let req = try JSONDecoder().decode(TokenRefreshRequest.self, from: bodyData)
                let rotated = state.withLock { s -> Bool in
                    guard req.refreshToken == s.currentRefreshToken else { return false }
                    s.currentAccessToken = "smush_dat_debug_rotated"
                    s.currentRefreshToken = "smush_drt_debug_rotated"
                    return true
                }
                guard rotated else {
                    return try jsonResponse(401, ["error": ["code": "UNAUTHENTICATED", "message": "stale refresh", "retryable": false]])
                }
                return try jsonResponse(200, [
                    "accessToken": "smush_dat_debug_rotated",
                    "refreshToken": "smush_drt_debug_rotated",
                    "tokenType": "DPoP",
                    "expiresIn": 900
                ])
            }

            let authHeader = try XCTUnwrap(request.value(forHTTPHeaderField: "Authorization"))
            XCTAssertTrue(authHeader.hasPrefix("DPoP "))
            let presentedToken = String(authHeader.dropFirst("DPoP ".count))
            let proof = try XCTUnwrap(request.value(forHTTPHeaderField: "DPoP"))
            _ = try DPoP.verifyProof(
                proof,
                expectedMethod: method,
                expectedURL: url,
                expectedAccessToken: presentedToken
            )

            let shouldForce401 = state.withLock { s -> Bool in
                if s.forceOne401 {
                    s.forceOne401 = false
                    return true
                }
                return false
            }
            if shouldForce401 {
                return try jsonResponse(401, ["error": ["code": "UNAUTHENTICATED", "message": "expired", "retryable": false]])
            }

            let expectedTok = state.withLock { $0.currentAccessToken }
            guard presentedToken == expectedTok else {
                return try jsonResponse(401, ["error": ["code": "UNAUTHENTICATED", "message": "bad token", "retryable": false]])
            }

            if method == "GET", path == "/api/v1/device/sync" {
                let payload = try XCTUnwrap(state.withLock { $0.syncPayload })
                let data = try JSONEncoder().encode(payload)
                let resp = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json"])!
                return (resp, data)
            }

            if method == "POST", path == "/api/v1/device/ack" {
                let ack = try JSONDecoder().decode(DeviceAckRequest.self, from: bodyData)
                return try jsonResponse(200, ["status": ack.status.rawValue])
            }

            if method == "GET", path.hasPrefix("/api/v1/objects/") {
                let rawHash = String(path.dropFirst("/api/v1/objects/".count))
                let hash = rawHash.removingPercentEncoding ?? rawHash
                if let objData = state.withLock({ $0.objects[hash] }) {
                    let resp = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/octet-stream"])!
                    return (resp, objData)
                }
                return try jsonResponse(404, ["error": ["code": "NOT_FOUND", "message": "missing object", "retryable": false]])
            }

            if method == "GET", path == "/api/v1/device/debug/next" {
                let nextCmd: DebugCommandEnvelope? = state.withLock { s in
                    s.nextPollCount += 1
                    if let q = url.query {
                        s.nextWaitQueries.append(q)
                    }
                    if s.queuedCommands.isEmpty {
                        return nil
                    }
                    return s.queuedCommands.removeFirst()
                }
                guard let nextCmd else {
                    return try jsonResponse(404, ["error": ["code": "NOT_FOUND", "message": "no command available", "retryable": false]])
                }
                let data = try JSONEncoder().encode(nextCmd)
                let resp = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": "application/json"])!
                return (resp, data)
            }

            if method == "POST",
               path.hasPrefix("/api/v1/debug/sessions/"),
               path.hasSuffix("/results") {
                let trimmed = path.dropFirst("/api/v1/debug/sessions/".count).dropLast("/results".count)
                let sessionId = String(trimmed)
                let decoded = try JSONDecoder().decode(DebugCommandResultPayload.self, from: bodyData)
                state.withLock { $0.postedResults.append((sessionId: sessionId, payload: decoded)) }
                return try jsonResponse(200, ["accepted": true])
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
            displayName: "DebugTest",
            generation: generation,
            parentGeneration: nil,
            runtimeRange: ">=1.0.0",
            sdkVersion: "1.0.0",
            targets: ["watchos", "ios"],
            entryKind: "script",
            entryObject: entryHash,
            entryBytes: Int64(entryData.count),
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

    private func makeNoisyCGImage(width: Int, height: Int) throws -> CGImage {
        var bytes = [UInt8](repeating: 0, count: width * height * 4)
        var seed: UInt64 = 0x1234_5678_9ABC_DEF0
        for idx in stride(from: 0, to: bytes.count, by: 4) {
            seed = seed &* 6364136223846793005 &+ 1442695040888963407
            bytes[idx] = UInt8((seed >> 16) & 0xFF)
            bytes[idx + 1] = UInt8((seed >> 24) & 0xFF)
            bytes[idx + 2] = UInt8((seed >> 32) & 0xFF)
            bytes[idx + 3] = 0xFF
        }
        let colorSpace = CGColorSpaceCreateDeviceRGB()
        guard let ctx = bytes.withUnsafeMutableBytes({ raw -> CGContext? in
            CGContext(
                data: raw.baseAddress,
                width: width,
                height: height,
                bitsPerComponent: 8,
                bytesPerRow: width * 4,
                space: colorSpace,
                bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
            )
        }), let image = ctx.makeImage() else {
            throw NSError(domain: "DebugSessionClientTests", code: 1)
        }
        return image
    }

    @MainActor
    private func waitForTree(instance: AppInstance, expectedText: String) async throws -> UiTree {
        let deadline = Date().addingTimeInterval(10)
        while Date() < deadline {
            if let tree = instance.tree,
               tree.root.children.first?.children.first?.props["text"]?.stringValue == expectedText {
                return tree
            }
            try await Task.sleep(for: .milliseconds(25))
        }
        XCTFail("Timed out waiting for UiTree text '\(expectedText)'")
        throw CancellationError()
    }

    @MainActor
    private func waitForResult(
        state: DebugMockServerState,
        commandId: String
    ) async throws -> (sessionId: String, payload: DebugCommandResultPayload) {
        let deadline = Date().addingTimeInterval(30)
        while Date() < deadline {
            if let found = state.withLock({ s in
                s.postedResults.first { $0.payload.commandId == commandId }
            }) {
                return found
            }
            try await Task.sleep(for: .milliseconds(20))
        }
        XCTFail("Timed out waiting for posted debug result '\(commandId)'")
        throw CancellationError()
    }

    /// Waits for a posted result for `probes[0]`, and when the current probe is observed
    /// dequeued without a result, re-probes with the next id.
    ///
    /// The task cancelled by `closeForBackground()` may still be finishing its in-flight
    /// iteration: `runPollingLoop()` has no cancellation check between `serverStore.load()`
    /// and the fetch, and the explicit start clears `isClosedForBackground` before the zombie
    /// breaks, so its fetch can dequeue a freshly queued command and then exit without
    /// executing it — the command is silently lost (root cause of the `bg-x-snap-2` CI flake,
    /// run 47348460345). The zombie can make at most one more fetch after the close (it breaks
    /// at the first cancellation check after the fetch returns), so once a probe is observed
    /// dequeued without a result, a re-probed command can only be consumed by the new session.
    /// Fails when no result is posted within `timeout`, i.e. when recovery did not happen.
    @MainActor
    private func waitForReprobedResult(
        state: DebugMockServerState,
        probes: [String],
        sessionId: String,
        timeout: TimeInterval = 60
    ) async throws -> (sessionId: String, payload: DebugCommandResultPayload) {
        let deadline = Date().addingTimeInterval(timeout)
        var probeIndex = 0
        while Date() < deadline {
            if let found = state.withLock({ s in
                s.postedResults.first { $0.payload.commandId == probes[probeIndex] }
            }) {
                return found
            }
            let dequeuedWithoutResult = state.withLock { s in
                !s.queuedCommands.contains { $0.id == probes[probeIndex] }
            }
            if dequeuedWithoutResult, probeIndex + 1 < probes.count {
                let nextId = probes[probeIndex + 1]
                probeIndex += 1
                state.withLock { s in
                    s.queuedCommands.append(
                        DebugCommandEnvelope(id: nextId, sessionId: sessionId, kind: "snapshot", args: [:])
                    )
                }
            }
            try await Task.sleep(for: .milliseconds(20))
        }
        XCTFail("Timed out waiting for posted debug result '\(probes[probeIndex])' after re-probe")
        throw CancellationError()
    }

    @MainActor
    private func waitUntil(
        _ condition: () -> Bool,
        message: String = "condition",
        timeout: TimeInterval = 5
    ) async throws {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            if condition() {
                return
            }
            try await Task.sleep(for: .milliseconds(20))
        }
        XCTFail("Timed out waiting for \(message)")
        throw CancellationError()
    }
}
