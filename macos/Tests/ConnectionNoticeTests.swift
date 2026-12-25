import XCTest
import UserNotifications

final class ConnectionNoticeTests: XCTestCase {
    func testSyncedEnabledPreferenceRequestsUndecidedNotificationPermission() {
        XCTAssertTrue(ConnectionNoticeAuthorization.shouldRequestPermission(
            status: .notDetermined,
            hasEnabledPreference: true
        ))
        XCTAssertFalse(ConnectionNoticeAuthorization.shouldRequestPermission(
            status: .authorized,
            hasEnabledPreference: true
        ))
        XCTAssertFalse(ConnectionNoticeAuthorization.shouldRequestPermission(
            status: .notDetermined,
            hasEnabledPreference: false
        ))
        XCTAssertTrue(ConnectionNoticeAuthorization.isDenied(.denied))
        XCTAssertFalse(ConnectionNoticeAuthorization.isDenied(.notDetermined))
    }

    func testDisconnectPayloadIncludesReconnectingHintOnlyWhenRetrying() {
        XCTAssertEqual(
            ConnectionNotice.disconnect(reconnecting: true).payload(chinese: true),
            .init(title: "XDial 意外断线", body: "正在重连…")
        )
        XCTAssertEqual(
            ConnectionNotice.disconnect(reconnecting: true).payload(chinese: false),
            .init(title: "XDial disconnected unexpectedly", body: "Reconnecting…")
        )
        XCTAssertEqual(
            ConnectionNotice.disconnect(reconnecting: false).payload(chinese: true),
            .init(title: "XDial 意外断线", body: "")
        )
        XCTAssertEqual(
            ConnectionNotice.disconnect(reconnecting: false).payload(chinese: false),
            .init(title: "XDial disconnected unexpectedly", body: "")
        )
    }

    func testReconnectedPayloadAndPreferenceKeyShareDisconnectSetting() {
        XCTAssertEqual(
            ConnectionNotice.reconnected.preferenceKey,
            ConnectionNotice.disconnectPreferenceKey
        )
        XCTAssertEqual(
            ConnectionNotice.reconnected.payload(chinese: true, scenarioName: "办公"),
            .init(title: "XDial 已重连", body: "办公")
        )
        XCTAssertEqual(
            ConnectionNotice.reconnected.payload(chinese: false, scenarioName: "Office"),
            .init(title: "XDial reconnected", body: "Office")
        )
        XCTAssertEqual(
            ConnectionNotice.reconnected.payload(chinese: true),
            .init(title: "XDial 已重连", body: "")
        )
    }

    func testLineProbeNoticeUsesDisconnectSettingAndOmitsScenarioName() {
        let notice = ConnectionNotice.lineProbesFailed
        XCTAssertEqual(notice.preferenceKey, ConnectionNotice.disconnectPreferenceKey)
        XCTAssertFalse(notice.answersUserAction)
        XCTAssertEqual(
            notice.payload(chinese: true, scenarioName: "办公"),
            .init(
                title: "XDial 线路测速失败",
                body: "当前场景正在使用的所有线路都已连续测速失败。请检查网络或重试。"
            )
        )
        XCTAssertEqual(
            notice.payload(chinese: false, scenarioName: "Office"),
            .init(
                title: "XDial line tests failed",
                body: "All active lines in the current scenario failed repeated latency tests. Check your network or try again."
            )
        )
    }

    func testReconnectStateNotifiesOnceAfterUnexpectedDisconnectRecovery() {
        var state = ConnectionReconnectNoticeState()
        XCTAssertNil(state.automaticReconnectCommitted(preferenceEpoch: "initial"))

        let disconnect = state.unexpectedDisconnect(
            willRetryNow: true,
            mayRecoverAutomatically: true,
            preferenceEpoch: "initial"
        )
        XCTAssertEqual(disconnect, .disconnect(reconnecting: true))
        XCTAssertTrue(state.awaitingReconnect)

        XCTAssertEqual(state.automaticReconnectCommitted(preferenceEpoch: "initial"), .reconnected)
        XCTAssertFalse(state.awaitingReconnect)
        XCTAssertNil(state.automaticReconnectCommitted(preferenceEpoch: "initial"))
    }

    func testReconnectStateKeepsAwaitingAcrossParkedRecoveryAndClearsOnTerminalOrManualStop() {
        var state = ConnectionReconnectNoticeState()
        // Immediately parked recovery does not claim active retrying, but still notifies once it later reconnects.
        let parkedDisconnect = state.unexpectedDisconnect(
            willRetryNow: false,
            mayRecoverAutomatically: true,
            preferenceEpoch: "initial"
        )
        XCTAssertEqual(parkedDisconnect, .disconnect(reconnecting: false))
        XCTAssertTrue(state.awaitingReconnect)
        XCTAssertEqual(state.automaticReconnectCommitted(preferenceEpoch: "initial"), .reconnected)

        // Manual disconnect or terminal failure clears pending reconnect notice.
        _ = state.unexpectedDisconnect(
            willRetryNow: true,
            mayRecoverAutomatically: true,
            preferenceEpoch: "initial"
        )
        state.clear()
        XCTAssertFalse(state.awaitingReconnect)
        XCTAssertNil(state.automaticReconnectCommitted(preferenceEpoch: "initial"))

        // Non-recoverable disconnect never arms a reconnect notice.
        let terminalDisconnect = state.unexpectedDisconnect(
            willRetryNow: false,
            mayRecoverAutomatically: false,
            preferenceEpoch: "initial"
        )
        XCTAssertEqual(terminalDisconnect, .disconnect(reconnecting: false))
        XCTAssertFalse(state.awaitingReconnect)
        XCTAssertNil(state.automaticReconnectCommitted(preferenceEpoch: "initial"))
    }

    func testReconnectStateStaysQuietWhenNoticePreferenceWasOffAtDisconnect() {
        var state = ConnectionReconnectNoticeState()
        _ = state.unexpectedDisconnect(
            willRetryNow: true,
            mayRecoverAutomatically: true,
            preferenceEpoch: nil
        )
        XCTAssertFalse(state.awaitingReconnect)
        XCTAssertNil(state.automaticReconnectCommitted(preferenceEpoch: "initial"))
    }

    func testPendingReconnectDefaultsRoundTripRespectsDisconnectPreference() {
        let suite = "com.xd.xdial.tests.notice.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }

        ConnectionNotice.markPendingReconnect(sessionID: "old", defaults: defaults)
        XCTAssertFalse(ConnectionNotice.consumePendingReconnect(defaults: defaults))

        ConnectionNotice.setDisconnectEnabled(true, defaults: defaults)
        ConnectionNotice.markPendingReconnect(sessionID: "old", defaults: defaults)
        XCTAssertTrue(ConnectionNotice.consumePendingReconnect(defaults: defaults))
        XCTAssertFalse(ConnectionNotice.consumePendingReconnect(defaults: defaults))

        ConnectionNotice.markPendingReconnect(sessionID: "old", defaults: defaults)
        ConnectionNotice.clearPendingReconnect(defaults: defaults)
        XCTAssertFalse(ConnectionNotice.consumePendingReconnect(defaults: defaults))
    }

    func testDisablingThenReenablingNoticesInvalidatesParkedRecovery() {
        let suite = "com.xd.xdial.tests.notice.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        ConnectionNotice.setDisconnectEnabled(true, defaults: defaults)
        var state = ConnectionReconnectNoticeState()
        _ = state.unexpectedDisconnect(willRetryNow: false, mayRecoverAutomatically: true,
                                       preferenceEpoch: ConnectionNotice.disconnectPreferenceEpoch(defaults: defaults))
        ConnectionNotice.setDisconnectEnabled(false, defaults: defaults)
        ConnectionNotice.setDisconnectEnabled(true, defaults: defaults)
        let currentEpoch = ConnectionNotice.disconnectPreferenceEpoch(defaults: defaults)
        XCTAssertNil(state.automaticReconnectCommitted(preferenceEpoch: currentEpoch))
        _ = state.unexpectedDisconnect(willRetryNow: true, mayRecoverAutomatically: true, preferenceEpoch: currentEpoch)
        XCTAssertEqual(state.automaticReconnectCommitted(preferenceEpoch: currentEpoch), .reconnected)
    }
}
