import Foundation
import XCTest
@testable import SmushCore

@MainActor
private final class FakeCapabilityHostUI: CapabilityHostUI {
    struct ToastCall: Equatable {
        let appId: String
        let text: String
        let durationMs: Int?
    }

    struct AlertCall: Equatable {
        let appId: String
        let title: String
        let message: String?
        let buttons: [String]
    }

    struct NavigationCall: Equatable {
        let appId: String
        let action: NavigationAction
    }

    struct OpenAppCall: Equatable {
        let appId: String
        let targetAppId: String
    }

    var toastCalls: [ToastCall] = []
    var alertCalls: [AlertCall] = []
    var navigationCalls: [NavigationCall] = []
    var openAppCalls: [OpenAppCall] = []
    var listInstalledCallCount: Int = 0

    var recordingBytes: Int? = 4
    var recordingCap: Int?
    var recordingGate: CheckedContinuation<Void, Never>?
    var pauseRecording = false
    var cancelRecording = false
    var nextDictationResult: (cancelled: Bool, text: String?) = (false, "hello")
    var dictationCalls: [(String, String?, Int)] = []
    var nextAlertResult: Int? = 0
    var navigationHandler: ((String, NavigationAction) throws -> JSONValue)?
    var openAppHandler: ((String, String) throws -> Void)?
    var installedAppsResult: [JSONValue] = []

    func showToast(appId: String, text: String, durationMs: Int?) {
        toastCalls.append(ToastCall(appId: appId, text: text, durationMs: durationMs))
    }

    func showAlert(appId: String, title: String, message: String?, buttons: [String]) async -> Int? {
        alertCalls.append(AlertCall(appId: appId, title: title, message: message, buttons: buttons))
        return nextAlertResult
    }

    func record(appId: String, maxSeconds: Int, maxBytes: Int) async -> (cancelled: Bool, fileURL: URL?, durationMs: Int) {
        recordingCap = maxBytes
        if pauseRecording { await withCheckedContinuation { recordingGate = $0 } }
        guard let recordingBytes else { return (true, nil, 0) }
        let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try? Data(repeating: 42, count: recordingBytes).write(to: url)
        return (cancelRecording, url, 1234)
    }

    func dictate(appId: String, prompt: String?, maxSeconds: Int) async -> (cancelled: Bool, text: String?) {
        dictationCalls.append((appId, prompt, maxSeconds))
        return nextDictationResult
    }

    func navigate(appId: String, action: NavigationAction) async throws -> JSONValue {
        navigationCalls.append(NavigationCall(appId: appId, action: action))
        if let navigationHandler {
            return try navigationHandler(appId, action)
        }
        switch action {
        case .push(let screen, _):
            return .object(["screen": .string(screen), "depth": .number(2)])
        case .replace(let screen, _):
            return .object(["screen": .string(screen), "depth": .number(1)])
        case .pop:
            return .object(["canPop": .bool(true), "screen": .string("root")])
        }
    }

    func openApp(appId: String, targetAppId: String) async throws {
        openAppCalls.append(OpenAppCall(appId: appId, targetAppId: targetAppId))
        if let openAppHandler {
            try openAppHandler(appId, targetAppId)
        }
    }

    func listInstalledApps() -> [JSONValue] {
        listInstalledCallCount += 1
        return installedAppsResult
    }
}

private actor FakeVoiceServer: ServerCapabilityClient {
    var lastAudio: Data?
    var lastProvider: String?
    var lastUUID: String?

    func call(method: String, args: JSONValue, appId: String, appUuid: String, idempotencyKey: String?) async throws -> JSONValue {
        throw SmushError(code: .UNAVAILABLE, message: "unused")
    }

    func transcribe(audio: Data, provider: String, appUuid: String) async throws -> JSONValue {
        lastAudio = audio
        lastProvider = provider
        lastUUID = appUuid
        return .object(["text": .string("hello"), "language": .string("en"), "durationMs": .number(1234)])
    }
}

final class HostUICapabilityTests: XCTestCase {
    private func makeBroker(hostUI: (any CapabilityHostUI)? = nil) -> (CapabilityBroker, URL) {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-hostui-tests-\(UUID().uuidString)", isDirectory: true)
        let broker = CapabilityBroker(baseDirectory: dir, hostUI: hostUI)
        return (broker, dir)
    }

    @MainActor
    func testRecordAndTranscribe() async throws {
        let host = FakeCapabilityHostUI()
        let server = FakeVoiceServer()
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let broker = CapabilityBroker(baseDirectory: dir, serverClient: server, hostUI: host)
        let uuid = "0a1b2c3d-0e0f-4111-8111-0d1e2f304152"
        let context = CapabilityBroker.AppContext(appId: "dev.smush.voice", grantedCapabilities: ["voice"], appUuid: uuid)
        let request = BridgeRequest(requestId: "record", method: "voice.record")
        let recorded = await broker.handle(request, context: context)
        let handle = try XCTUnwrap(recorded.result?["handle"]?.stringValue)
        XCTAssertNotNil(handle.range(of: "^[A-Za-z0-9_-]{16}$", options: .regularExpression))
        XCTAssertEqual(recorded.result?["bytes"]?.intValue, 4)
        XCTAssertEqual(recorded.result?["durationMs"]?.intValue, 1234)
        let transcribe = BridgeRequest(requestId: "transcribe", method: "voice.transcribe", args: ["handle": .string(handle), "provider": "speech"])
        let result = await broker.handle(transcribe, context: context)
        XCTAssertEqual(result.result?["text"]?.stringValue, "hello")
        XCTAssertEqual(result.result?["language"]?.stringValue, "en")
        XCTAssertEqual(result.result?["durationMs"]?.intValue, 1234)
        let audio = await server.lastAudio
        let provider = await server.lastProvider
        let appUUID = await server.lastUUID
        XCTAssertEqual(audio, Data(repeating: 42, count: 4))
        XCTAssertEqual(provider, "speech")
        XCTAssertEqual(appUUID, uuid)
        let other = CapabilityBroker.AppContext(appId: "dev.smush.other", grantedCapabilities: ["voice"], appUuid: uuid)
        let missing = await broker.handle(transcribe, context: other)
        XCTAssertEqual(missing.error?.code, .NOT_FOUND)
        let unknown = await broker.handle(BridgeRequest(requestId: "unknown", method: "voice.transcribe", args: ["handle": "unknown_handle"]), context: context)
        XCTAssertEqual(unknown.error?.code, .NOT_FOUND)
        host.recordingBytes = nil
        let denied = await broker.handle(request, context: context)
        XCTAssertEqual(denied.error?.code, .DENIED)
        host.recordingBytes = 4
        host.cancelRecording = true
        let cancelled = await broker.handle(request, context: context)
        XCTAssertEqual(cancelled.result?["cancelled"]?.boolValue, true)
        host.cancelRecording = false
        host.recordingBytes = 10_485_761
        let quota = await broker.handle(request, context: context)
        XCTAssertEqual(quota.error?.code, .QUOTA)
    }

    @MainActor
    func testRecordingReservationBlocksOtherBrokerWritesAndReleases() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let host = FakeCapabilityHostUI()
        host.pauseRecording = true
        let first = CapabilityBroker(baseDirectory: dir, maxStorageBytes: 8192, hostUI: host)
        let second = CapabilityBroker(baseDirectory: dir, maxStorageBytes: 8192)
        let context = CapabilityBroker.AppContext(appId: "test.voice", grantedCapabilities: ["voice", "storage.files"])
        let task = Task { await first.handle(BridgeRequest(requestId: "record", method: "voice.record"), context: context) }
        while host.recordingGate == nil { await Task.yield() }
        XCTAssertEqual(host.recordingCap, 8192)
        let write = BridgeRequest(requestId: "write", method: "files.write", args: ["path": "a", "data": "hello"])
        let blocked = await second.handle(write, context: context)
        XCTAssertEqual(blocked.error?.code, .QUOTA)
        host.recordingGate?.resume()
        host.recordingGate = nil
        let result = await task.value
        XCTAssertTrue(result.ok)
        let accepted = await second.handle(write, context: context)
        XCTAssertTrue(accepted.ok)
    }

    @MainActor
    func testRecordingPrunesOldAndExcessFiles() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let voice = dir.appendingPathComponent("apps/test.voice/voice")
        try FileManager.default.createDirectory(at: voice, withIntermediateDirectories: true)
        let now = Date()
        for i in 0..<22 {
            let file = voice.appendingPathComponent("\(i).m4a")
            try Data([1]).write(to: file)
            let age = i == 0 ? 8 * 24 * 3600 : i
            try FileManager.default.setAttributes([.modificationDate: now.addingTimeInterval(-Double(age))], ofItemAtPath: file.path)
        }
        let host = FakeCapabilityHostUI()
        host.cancelRecording = true
        let broker = CapabilityBroker(baseDirectory: dir, hostUI: host)
        let context = CapabilityBroker.AppContext(appId: "test.voice", grantedCapabilities: ["voice"])
        let result = await broker.handle(BridgeRequest(requestId: "record", method: "voice.record"), context: context)
        XCTAssertTrue(result.ok)
        let remaining = try FileManager.default.contentsOfDirectory(atPath: voice.path)
        XCTAssertEqual(remaining.count, 20)
        XCTAssertFalse(remaining.contains("0.m4a"))
        XCTAssertFalse(remaining.contains("21.m4a"))
    }

    @MainActor
    func testDictation() async throws {
        let host = FakeCapabilityHostUI()
        let (broker, dir) = makeBroker(hostUI: host)
        defer { try? FileManager.default.removeItem(at: dir) }
        let context = CapabilityBroker.AppContext(appId: "dev.smush.voice", grantedCapabilities: ["voice"])
        let response = await broker.handle(BridgeRequest(requestId: "voice", method: "voice.dictate", args: ["mode": "short", "prompt": "Speak", "maxSeconds": 12]), context: context)
        XCTAssertEqual(response.result?["text"]?.stringValue, "hello")
        XCTAssertEqual(response.result?["source"]?.stringValue, "typed")
        XCTAssertEqual(response.result?["cancelled"]?.boolValue, false)
        XCTAssertEqual(host.dictationCalls.last?.0, "dev.smush.voice")
        XCTAssertEqual(host.dictationCalls.last?.1, "Speak")
        XCTAssertEqual(host.dictationCalls.last?.2, 12)
        host.nextDictationResult = (true, nil)
        let cancelled = await broker.handle(BridgeRequest(requestId: "cancel", method: "voice.dictate"), context: context)
        XCTAssertEqual(cancelled.result?["cancelled"]?.boolValue, true)
        XCTAssertNil(cancelled.result?["text"])
        host.nextDictationResult = (false, String(repeating: "x", count: 32769))
        let long = await broker.handle(BridgeRequest(requestId: "long", method: "voice.dictate"), context: context)
        XCTAssertEqual(long.result?["text"]?.stringValue?.count, 32768)
        let invalid: [[String: JSONValue]] = [
            ["extra": true], ["mode": "other"], ["mode": 1], ["prompt": ""],
            ["prompt": .string(String(repeating: "x", count: 257))], ["maxSeconds": 0],
            ["maxSeconds": 121], ["maxSeconds": 1.5]
        ]
        for args in invalid {
            let result = await broker.handle(BridgeRequest(requestId: "invalid", method: "voice.dictate", args: args), context: context)
            XCTAssertEqual(result.error?.code, .INVALID_ARGUMENT)
        }
        let (noHost, otherDir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: otherDir) }
        let unavailable = await noHost.handle(BridgeRequest(requestId: "missing", method: "voice.dictate"), context: context)
        XCTAssertEqual(unavailable.error?.code, .UNAVAILABLE)
        let denied = await noHost.handle(BridgeRequest(requestId: "denied", method: "voice.dictate"), context: .init(appId: "dev.smush.voice"))
        XCTAssertEqual(denied.error?.code, .DENIED)
    }

    func testNilHostUIReturnsUnavailableAfterGrantChecks() async throws {
        let (broker, dir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        let ungranted = CapabilityBroker.AppContext(appId: "dev.smush.notes")
        let launcherGranted = CapabilityBroker.AppContext(
            appId: "dev.smush.launcher",
            grantedCapabilities: ["launcher"]
        )

        let grantFreeCases: [(String, [String: JSONValue])] = [
            ("ui.toast", ["message": "Saved"]),
            ("ui.alert", ["title": "Confirm"]),
            ("navigation.push", ["screen": "detail"]),
            ("navigation.replace", ["screen": "done"]),
            ("navigation.pop", [:])
        ]

        for (method, args) in grantFreeCases {
            let resp = await broker.handle(
                BridgeRequest(requestId: "nil-\(method)", method: method, args: args),
                context: ungranted
            )
            XCTAssertFalse(resp.ok, method)
            XCTAssertEqual(resp.error?.code, .UNAVAILABLE, method)
        }

        let deniedApps = await broker.handle(
            BridgeRequest(requestId: "nil-apps-denied", method: "apps.listInstalled"),
            context: ungranted
        )
        XCTAssertFalse(deniedApps.ok)
        XCTAssertEqual(deniedApps.error?.code, .DENIED)

        let deniedOpen = await broker.handle(
            BridgeRequest(requestId: "nil-open-denied", method: "navigation.openApp", args: ["appId": "dev.smush.other"]),
            context: ungranted
        )
        XCTAssertFalse(deniedOpen.ok)
        XCTAssertEqual(deniedOpen.error?.code, .DENIED)

        let unavailableApps = await broker.handle(
            BridgeRequest(requestId: "nil-apps-unavail", method: "apps.listInstalled"),
            context: launcherGranted
        )
        XCTAssertFalse(unavailableApps.ok)
        XCTAssertEqual(unavailableApps.error?.code, .UNAVAILABLE)

        let unavailableOpen = await broker.handle(
            BridgeRequest(requestId: "nil-open-unavail", method: "navigation.openApp", args: ["appId": "dev.smush.other"]),
            context: launcherGranted
        )
        XCTAssertFalse(unavailableOpen.ok)
        XCTAssertEqual(unavailableOpen.error?.code, .UNAVAILABLE)
    }

    @MainActor
    func testWeakHostUIReferenceDoesNotRetainHost() async throws {
        let (broker, dir) = makeBroker()
        defer { try? FileManager.default.removeItem(at: dir) }

        var host: FakeCapabilityHostUI? = FakeCapabilityHostUI()
        await broker.setHostUI(host)

        let ctx = CapabilityBroker.AppContext(appId: "dev.smush.weak")
        let first = await broker.handle(
            BridgeRequest(requestId: "w1", method: "ui.toast", args: ["message": "Hello"]),
            context: ctx
        )
        XCTAssertTrue(first.ok)

        host = nil
        let afterRelease = await broker.handle(
            BridgeRequest(requestId: "w2", method: "ui.toast", args: ["message": "After"]),
            context: ctx
        )
        XCTAssertFalse(afterRelease.ok)
        XCTAssertEqual(afterRelease.error?.code, .UNAVAILABLE)
    }

    @MainActor
    func testToastDispatchAndArgValidation() async throws {
        let host = FakeCapabilityHostUI()
        let (broker, dir) = makeBroker(hostUI: host)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctx = CapabilityBroker.AppContext(appId: "dev.smush.toast")

        let okResp = await broker.handle(
            BridgeRequest(requestId: "t1", method: "ui.toast", args: ["message": "Saved", "kind": "success"]),
            context: ctx
        )
        XCTAssertTrue(okResp.ok)
        XCTAssertEqual(okResp.result?["shown"]?.boolValue, true)
        XCTAssertEqual(host.toastCalls, [.init(appId: "dev.smush.toast", text: "Saved", durationMs: nil)])

        let missingMsg = await broker.handle(
            BridgeRequest(requestId: "t2", method: "ui.toast", args: [:]),
            context: ctx
        )
        XCTAssertEqual(missingMsg.error?.code, .INVALID_ARGUMENT)

        let emptyMsg = await broker.handle(
            BridgeRequest(requestId: "t3", method: "ui.toast", args: ["message": ""]),
            context: ctx
        )
        XCTAssertEqual(emptyMsg.error?.code, .INVALID_ARGUMENT)

        let tooLong = String(repeating: "a", count: 513)
        let overLimit = await broker.handle(
            BridgeRequest(requestId: "t4", method: "ui.toast", args: ["message": .string(tooLong)]),
            context: ctx
        )
        XCTAssertEqual(overLimit.error?.code, .INVALID_ARGUMENT)

        let badKind = await broker.handle(
            BridgeRequest(requestId: "t5", method: "ui.toast", args: ["message": "Hi", "kind": "urgent"]),
            context: ctx
        )
        XCTAssertEqual(badKind.error?.code, .INVALID_ARGUMENT)

        let extraArg = await broker.handle(
            BridgeRequest(requestId: "t6", method: "ui.toast", args: ["message": "Hi", "extra": true]),
            context: ctx
        )
        XCTAssertEqual(extraArg.error?.code, .INVALID_ARGUMENT)
        XCTAssertEqual(host.toastCalls.count, 1)
    }

    @MainActor
    func testAlertButtonIndexDismissalAndArgValidation() async throws {
        let host = FakeCapabilityHostUI()
        let (broker, dir) = makeBroker(hostUI: host)
        defer { try? FileManager.default.removeItem(at: dir) }

        let ctx = CapabilityBroker.AppContext(appId: "dev.smush.alert")

        host.nextAlertResult = 1
        let chosen = await broker.handle(
            BridgeRequest(
                requestId: "a1",
                method: "ui.alert",
                args: ["title": "Delete entry?", "message": "Cannot undo", "buttons": ["Cancel", "Delete"]]
            ),
            context: ctx
        )
        XCTAssertTrue(chosen.ok)
        XCTAssertEqual(chosen.result?["index"]?.intValue, 1)
        XCTAssertEqual(chosen.result?["label"]?.stringValue, "Delete")
        XCTAssertEqual(chosen.result?["dismissed"]?.boolValue, false)
        XCTAssertEqual(
            host.alertCalls.last,
            .init(appId: "dev.smush.alert", title: "Delete entry?", message: "Cannot undo", buttons: ["Cancel", "Delete"])
        )

        host.nextAlertResult = 0
        let defaultBtn = await broker.handle(
            BridgeRequest(requestId: "a2", method: "ui.alert", args: ["title": "Notice"]),
            context: ctx
        )
        XCTAssertTrue(defaultBtn.ok)
        XCTAssertEqual(defaultBtn.result?["index"]?.intValue, 0)
        XCTAssertEqual(defaultBtn.result?["label"]?.stringValue, "OK")
        XCTAssertEqual(defaultBtn.result?["dismissed"]?.boolValue, false)
        XCTAssertEqual(host.alertCalls.last?.buttons, ["OK"])

        host.nextAlertResult = nil
        let dismissed = await broker.handle(
            BridgeRequest(requestId: "a3", method: "ui.alert", args: ["title": "Confirm?", "buttons": ["Yes", "No"]]),
            context: ctx
        )
        XCTAssertTrue(dismissed.ok)
        XCTAssertEqual(dismissed.result?["index"]?.intValue, -1)
        XCTAssertEqual(dismissed.result?["dismissed"]?.boolValue, true)
        XCTAssertNil(dismissed.result?["label"])

        let emptyTitle = await broker.handle(
            BridgeRequest(requestId: "a4", method: "ui.alert", args: ["title": ""]),
            context: ctx
        )
        XCTAssertEqual(emptyTitle.error?.code, .INVALID_ARGUMENT)

        let longTitle = String(repeating: "t", count: 257)
        let overTitle = await broker.handle(
            BridgeRequest(requestId: "a5", method: "ui.alert", args: ["title": .string(longTitle)]),
            context: ctx
        )
        XCTAssertEqual(overTitle.error?.code, .INVALID_ARGUMENT)

        let emptyButtons = await broker.handle(
            BridgeRequest(requestId: "a6", method: "ui.alert", args: ["title": "Bad", "buttons": []]),
            context: ctx
        )
        XCTAssertEqual(emptyButtons.error?.code, .INVALID_ARGUMENT)

        let fourButtons = await broker.handle(
            BridgeRequest(
                requestId: "a7",
                method: "ui.alert",
                args: ["title": "Bad", "buttons": ["One", "Two", "Three", "Four"]]
            ),
            context: ctx
        )
        XCTAssertEqual(fourButtons.error?.code, .INVALID_ARGUMENT)

        let emptyButtonLabel = await broker.handle(
            BridgeRequest(requestId: "a8", method: "ui.alert", args: ["title": "Bad", "buttons": [""]]),
            context: ctx
        )
        XCTAssertEqual(emptyButtonLabel.error?.code, .INVALID_ARGUMENT)

        let longButtonLabel = String(repeating: "b", count: 65)
        let overButtonLabel = await broker.handle(
            BridgeRequest(requestId: "a9", method: "ui.alert", args: ["title": "Bad", "buttons": [.string(longButtonLabel)]]),
            context: ctx
        )
        XCTAssertEqual(overButtonLabel.error?.code, .INVALID_ARGUMENT)

        let longMessage = String(repeating: "m", count: 4097)
        let overMessage = await broker.handle(
            BridgeRequest(requestId: "a10", method: "ui.alert", args: ["title": "Bad", "message": .string(longMessage)]),
            context: ctx
        )
        XCTAssertEqual(overMessage.error?.code, .INVALID_ARGUMENT)
    }

    @MainActor
    func testNavigationDispatchGrantsAndArgValidation() async throws {
        let host = FakeCapabilityHostUI()
        let (broker, dir) = makeBroker(hostUI: host)
        defer { try? FileManager.default.removeItem(at: dir) }

        let regularApp = CapabilityBroker.AppContext(appId: "dev.smush.notes", grantedCapabilities: ["storage.local"])
        let launcherApp = CapabilityBroker.AppContext(appId: "dev.smush.launcher", grantedCapabilities: ["launcher"])

        let pushResp = await broker.handle(
            BridgeRequest(
                requestId: "n1",
                method: "navigation.push",
                args: ["screen": "detail", "params": ["entryId": "3f2a"]]
            ),
            context: regularApp
        )
        XCTAssertTrue(pushResp.ok)
        XCTAssertEqual(pushResp.result?["screen"]?.stringValue, "detail")
        XCTAssertEqual(pushResp.result?["depth"]?.intValue, 2)
        XCTAssertEqual(
            host.navigationCalls.last,
            .init(appId: "dev.smush.notes", action: .push(screen: "detail", params: ["entryId": "3f2a"]))
        )

        let replaceResp = await broker.handle(
            BridgeRequest(requestId: "n2", method: "navigation.replace", args: ["screen": "done"]),
            context: regularApp
        )
        XCTAssertTrue(replaceResp.ok)
        XCTAssertEqual(replaceResp.result?["screen"]?.stringValue, "done")
        XCTAssertEqual(replaceResp.result?["depth"]?.intValue, 1)

        let popResp = await broker.handle(
            BridgeRequest(requestId: "n3", method: "navigation.pop"),
            context: regularApp
        )
        XCTAssertTrue(popResp.ok)
        XCTAssertEqual(popResp.result?["canPop"]?.boolValue, true)

        let badScreen = await broker.handle(
            BridgeRequest(requestId: "n4", method: "navigation.push", args: ["screen": "DetailScreen"]),
            context: regularApp
        )
        XCTAssertEqual(badScreen.error?.code, .INVALID_ARGUMENT)

        let badPop = await broker.handle(
            BridgeRequest(requestId: "n5", method: "navigation.pop", args: ["extra": 1]),
            context: regularApp
        )
        XCTAssertEqual(badPop.error?.code, .INVALID_ARGUMENT)

        // Too many param keys (>64)
        var tooManyParams: [String: JSONValue] = [:]
        for idx in 0..<65 {
            tooManyParams["k\(idx)"] = .number(Double(idx))
        }
        let overParams = await broker.handle(
            BridgeRequest(
                requestId: "n6",
                method: "navigation.push",
                args: ["screen": "detail", "params": .object(tooManyParams)]
            ),
            context: regularApp
        )
        XCTAssertEqual(overParams.error?.code, .INVALID_ARGUMENT)

        // navigation.openApp requires launcher grant
        let openDenied = await broker.handle(
            BridgeRequest(requestId: "n7", method: "navigation.openApp", args: ["appId": "com.example.timer"]),
            context: regularApp
        )
        XCTAssertFalse(openDenied.ok)
        XCTAssertEqual(openDenied.error?.code, .DENIED)

        let openInvalidId = await broker.handle(
            BridgeRequest(requestId: "n8", method: "navigation.openApp", args: ["appId": "NotValidAppId"]),
            context: launcherApp
        )
        XCTAssertEqual(openInvalidId.error?.code, .INVALID_ARGUMENT)

        let openOk = await broker.handle(
            BridgeRequest(
                requestId: "n9",
                method: "navigation.openApp",
                args: ["appId": "com.example.idea-inbox", "screen": "compose"]
            ),
            context: launcherApp
        )
        XCTAssertTrue(openOk.ok)
        XCTAssertEqual(openOk.result?["opened"]?.boolValue, true)
        XCTAssertEqual(
            host.openAppCalls.last,
            .init(appId: "dev.smush.launcher", targetAppId: "com.example.idea-inbox")
        )

        host.openAppHandler = { _, target in
            throw SmushError(code: .NOT_FOUND, message: "Missing \(target)")
        }
        let openMissing = await broker.handle(
            BridgeRequest(requestId: "n10", method: "navigation.openApp", args: ["appId": "com.example.missing"]),
            context: launcherApp
        )
        XCTAssertFalse(openMissing.ok)
        XCTAssertEqual(openMissing.error?.code, .NOT_FOUND)
    }

    @MainActor
    func testAppsListInstalledGrantsDispatchAndValidation() async throws {
        let host = FakeCapabilityHostUI()
        host.installedAppsResult = [
            .object(["appId": "com.example.idea-inbox", "name": "Idea Inbox", "generation": .number(14)]),
            .object(["appId": "com.example.timer", "name": "Timer", "generation": .number(3)])
        ]
        let (broker, dir) = makeBroker(hostUI: host)
        defer { try? FileManager.default.removeItem(at: dir) }

        let regularApp = CapabilityBroker.AppContext(appId: "dev.smush.notes", grantedCapabilities: ["storage.local"])
        let launcherApp = CapabilityBroker.AppContext(appId: "dev.smush.launcher", grantedCapabilities: ["launcher"])

        let denied = await broker.handle(
            BridgeRequest(requestId: "al1", method: "apps.listInstalled"),
            context: regularApp
        )
        XCTAssertFalse(denied.ok)
        XCTAssertEqual(denied.error?.code, .DENIED)
        XCTAssertEqual(host.listInstalledCallCount, 0)

        let invalidArgs = await broker.handle(
            BridgeRequest(requestId: "al2", method: "apps.listInstalled", args: ["filter": "all"]),
            context: launcherApp
        )
        XCTAssertEqual(invalidArgs.error?.code, .INVALID_ARGUMENT)
        XCTAssertEqual(host.listInstalledCallCount, 0)

        let allowed = await broker.handle(
            BridgeRequest(requestId: "al3", method: "apps.listInstalled"),
            context: launcherApp
        )
        XCTAssertTrue(allowed.ok)
        let rows = try XCTUnwrap(allowed.result?.arrayValue)
        XCTAssertEqual(rows.count, 2)
        XCTAssertEqual(rows.first?["appId"]?.stringValue, "com.example.idea-inbox")
        XCTAssertEqual(rows.first?["generation"]?.intValue, 14)
        XCTAssertEqual(host.listInstalledCallCount, 1)
    }

    @MainActor
    func testSmushHostControllerConformsAndHandlesToastAlertNavigationAndInstalledApps() async throws {
        let tempRoot = FileManager.default.temporaryDirectory
            .appendingPathComponent("smush-controller-hostui-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: tempRoot) }

        let broker = CapabilityBroker(
            baseDirectory: tempRoot.appendingPathComponent("storage", isDirectory: true),
            profile: .watch
        )
        let controller = SmushHostController(
            profile: .watch,
            broker: broker,
            releaseCache: ReleaseCache(baseDirectory: tempRoot.appendingPathComponent("releases", isDirectory: true)),
            serverStore: ServerStore(inMemoryOnly: true),
            deviceKey: DeviceKey.ephemeralForTesting()
        )
        await broker.setHostUI(controller)

        let statusAvailable = await broker.handle(
            BridgeRequest(requestId: "st1", method: "capabilities.status", args: ["method": "ui.toast"]),
            context: CapabilityBroker.AppContext(appId: "dev.smush.host")
        )
        XCTAssertTrue(statusAvailable.ok)
        XCTAssertEqual(statusAvailable.result?["available"]?.boolValue, true)

        let dictationTask = Task { @MainActor in
            await controller.dictate(appId: "dev.smush.host", prompt: "Type", maxSeconds: 30)
        }
        await Task.yield()
        XCTAssertEqual(controller.pendingDictation?.prompt, "Type")
        controller.resolvePendingDictation(text: "typed")
        controller.resolvePendingDictation(text: nil)
        let dictation = await dictationTask.value
        XCTAssertFalse(dictation.cancelled)
        XCTAssertEqual(dictation.text, "typed")
        let timeoutTask = Task { @MainActor in
            await controller.dictate(appId: "dev.smush.host", prompt: nil, maxSeconds: 1)
        }
        let timedOut = await timeoutTask.value
        XCTAssertTrue(timedOut.cancelled)
        XCTAssertNil(controller.pendingDictation)

        // Toast
        controller.showToast(appId: "dev.smush.host", text: "Saved!", durationMs: 5000)
        XCTAssertEqual(controller.activeToast?.text, "Saved!")

        // Alert selection and single-resume dismissal safety
        let alertTask = Task { @MainActor in
            await controller.showAlert(
                appId: "dev.smush.host",
                title: "Delete?",
                message: "Permanent",
                buttons: ["Cancel", "Delete"]
            )
        }
        await Task.yield()
        XCTAssertEqual(controller.pendingAlert?.title, "Delete?")
        controller.resolvePendingAlert(index: 1)
        // Double-resolve must be a safe no-op
        controller.resolvePendingAlert(index: nil)
        let chosen = await alertTask.value
        XCTAssertEqual(chosen, 1)
        XCTAssertNil(controller.pendingAlert)

        let dismissTask = Task { @MainActor in
            await controller.showAlert(appId: "dev.smush.host", title: "Dismiss me", message: nil, buttons: ["OK"])
        }
        await Task.yield()
        controller.resolvePendingAlert(index: nil)
        let dismissedResult = await dismissTask.value
        XCTAssertNil(dismissedResult)

        // Navigation stack push / replace / pop
        let pushed = try await controller.navigate(
            appId: "dev.smush.host",
            action: .push(screen: "detail", params: ["id": "42"])
        )
        XCTAssertEqual(pushed["screen"]?.stringValue, "detail")
        XCTAssertEqual(pushed["depth"]?.intValue, 2)

        let replaced = try await controller.navigate(
            appId: "dev.smush.host",
            action: .replace(screen: "edit", params: nil)
        )
        XCTAssertEqual(replaced["screen"]?.stringValue, "edit")
        XCTAssertEqual(replaced["depth"]?.intValue, 2)

        let popped = try await controller.navigate(appId: "dev.smush.host", action: .pop)
        XCTAssertEqual(popped["canPop"]?.boolValue, true)
        XCTAssertEqual(popped["screen"]?.stringValue, "root")

        let poppedAtRoot = try await controller.navigate(appId: "dev.smush.host", action: .pop)
        XCTAssertEqual(poppedAtRoot["canPop"]?.boolValue, false)
        XCTAssertEqual(poppedAtRoot["screen"]?.stringValue, "root")

        // Installed apps projection
        controller.installedApps = [
            ReleaseCache.CachedAppSummary(
                appId: "com.example.timer",
                appUuid: nil,
                displayName: "Timer",
                isLauncher: false,
                currentGeneration: 3,
                previousGeneration: nil,
                highestSeenSequence: 3,
                activeDeploymentSequence: 3,
                lastFailure: nil
            ),
            ReleaseCache.CachedAppSummary(
                appId: "com.example.broken",
                appUuid: nil,
                displayName: "Broken",
                isLauncher: false,
                currentGeneration: nil,
                previousGeneration: nil,
                highestSeenSequence: 0,
                activeDeploymentSequence: nil,
                lastFailure: "boot failed"
            )
        ]
        let listed = controller.listInstalledApps()
        XCTAssertEqual(listed.count, 1)
        XCTAssertEqual(listed.first?["appId"]?.stringValue, "com.example.timer")
        XCTAssertEqual(listed.first?["name"]?.stringValue, "Timer")
        XCTAssertEqual(listed.first?["generation"]?.intValue, 3)

        // openApp for missing app throws NOT_FOUND
        do {
            try await controller.openApp(appId: "com.example.launcher", targetAppId: "com.example.missing")
            XCTFail("Expected NOT_FOUND for missing app")
        } catch let err as SmushError {
            XCTAssertEqual(err.code, .NOT_FOUND)
        }
    }
}
