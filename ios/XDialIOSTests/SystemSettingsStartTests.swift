import XCTest
@testable import XDial

/// iOS「设置 › VPN」开关所用启动包的保留、刷新、撤销规则，以及没有启动包时的提示。
@MainActor
final class SystemSettingsStartTests: XCTestCase {
    private var defaults: UserDefaults!
    private var suiteName: String!

    override func setUp() {
        super.setUp()
        suiteName = "SystemSettingsStartTests." + UUID().uuidString
        defaults = UserDefaults(suiteName: suiteName)
    }

    override func tearDown() {
        defaults.removePersistentDomain(forName: suiteName)
        defaults = nil
        suiteName = nil
        super.tearDown()
    }

    private func anyConnect(password: String = "secret", scenarioID: String = "home") -> OnDemandStartEnvelope {
        OnDemandStartEnvelope(
            transport: "anyconnect",
            parameters: [
                "server": "gateway.example.com",
                "username": "tester",
                "password": password,
                "scenario_id": scenarioID,
            ],
            configJSON: "{\"route\":{}}"
        )
    }

    private func standalone(scenarioID: String = "direct") -> OnDemandStartEnvelope {
        OnDemandStartEnvelope(
            transport: "standalone",
            parameters: ["scenario_id": scenarioID],
            configJSON: "{\"route\":{}}"
        )
    }

    func testSystemSettingsPackageIsStoredApartFromOnDemandIntent() {
        // 按需启动包的位置不变：存在即代表系统接管意图，老版本写下的包照常读取。
        XCTAssertEqual(OnDemandStartEnvelopeStore.Slot.onDemand.account, "start-envelope-v1")
        XCTAssertEqual(OnDemandStartEnvelopeStore.Slot.systemSettings.account, "system-settings-start-v1")
        XCTAssertEqual(Set(OnDemandStartEnvelopeStore.Slot.allCases.map(\.account)).count,
                       OnDemandStartEnvelopeStore.Slot.allCases.count)
    }

    func testRefreshKeepsTheAccountThatAlreadyConnected() {
        let stored = anyConnect()
        // 换场景、改规则：账号没变就换上新包。
        XCTAssertTrue(SystemSettingsStartPolicy.mayRefresh(stored: stored, with: anyConnect(scenarioID: "office")))
        XCTAssertTrue(SystemSettingsStartPolicy.mayRefresh(stored: stored, with: standalone()))
        XCTAssertTrue(SystemSettingsStartPolicy.mayRefresh(stored: standalone(), with: standalone(scenarioID: "other")))
        // 改了密码，或从不需要账号的场景换到需要账号的场景：撤销，等在 App 里连接成功再保存。
        XCTAssertFalse(SystemSettingsStartPolicy.mayRefresh(stored: stored, with: anyConnect(password: "changed")))
        XCTAssertFalse(SystemSettingsStartPolicy.mayRefresh(stored: standalone(), with: anyConnect()))
        // 无效的包不参与刷新。
        let invalid = OnDemandStartEnvelope(transport: "anyconnect", parameters: [:], configJSON: "")
        XCTAssertFalse(SystemSettingsStartPolicy.mayRefresh(stored: stored, with: invalid))
        XCTAssertFalse(SystemSettingsStartPolicy.mayRefresh(stored: invalid, with: standalone()))
    }

    func testOnlyPermanentFailuresOfASystemSettingsStartRevokeThePackage() {
        XCTAssertTrue(SystemSettingsStartPolicy.shouldRevoke(
            afterFailureStage: "engine_failed", startSource: .systemSettings
        ))
        XCTAssertTrue(SystemSettingsStartPolicy.shouldRevoke(
            afterFailureStage: "preparation_failed", startSource: .systemSettings
        ))
        // 网络暂时不可用：保留，下次再试。
        XCTAssertFalse(SystemSettingsStartPolicy.shouldRevoke(
            afterFailureStage: "preparation_network_unavailable", startSource: .systemSettings
        ))
        XCTAssertFalse(SystemSettingsStartPolicy.shouldRevoke(
            afterFailureStage: "underlay_interface_failed", startSource: .systemSettings
        ))
        // 没找到启动包时 startSource 是上一次的记录。
        XCTAssertFalse(SystemSettingsStartPolicy.shouldRevoke(
            afterFailureStage: "start_bundle_missing", startSource: .systemSettings
        ))
        // App 或按需重连发起的连接失败，不影响上次成功保存的包。
        XCTAssertFalse(SystemSettingsStartPolicy.shouldRevoke(afterFailureStage: "engine_failed", startSource: .app))
        XCTAssertFalse(SystemSettingsStartPolicy.shouldRevoke(afterFailureStage: "engine_failed", startSource: .onDemand))
        XCTAssertFalse(SystemSettingsStartPolicy.shouldRevoke(afterFailureStage: "engine_failed", startSource: nil))
    }

    func testOnlyTheAppsOwnStartIsSavedAsTheSystemSettingsPackage() {
        XCTAssertTrue(SystemSettingsStartPolicy.retainsAppStart(startSource: .app))
        // 从系统开关或按需重连拉起的隧道：App 内存里的旧包可能早于断开期间的刷新，不能写回。
        XCTAssertFalse(SystemSettingsStartPolicy.retainsAppStart(startSource: .systemSettings))
        XCTAssertFalse(SystemSettingsStartPolicy.retainsAppStart(startSource: .onDemand))
        XCTAssertFalse(SystemSettingsStartPolicy.retainsAppStart(startSource: nil))
    }

    func testPreferenceDefaultsOnAndStartSourceRoundTrips() {
        XCTAssertTrue(SystemSettingsStartPolicy.isAllowed(defaults: defaults))
        XCTAssertTrue(SystemSettingsStartPolicy.isAllowed(defaults: nil))
        defaults.set(false, forKey: SystemSettingsStartPolicy.allowedPreferenceKey)
        XCTAssertFalse(SystemSettingsStartPolicy.isAllowed(defaults: defaults))

        XCTAssertNil(SystemSettingsStartPolicy.lastStartSource(defaults: defaults))
        for source in [SystemSettingsStartPolicy.StartSource.app, .onDemand, .systemSettings] {
            SystemSettingsStartPolicy.recordStartSource(source, defaults: defaults)
            XCTAssertEqual(SystemSettingsStartPolicy.lastStartSource(defaults: defaults), source)
        }
        defaults.set("unknown", forKey: SystemSettingsStartPolicy.startSourceKey)
        XCTAssertNil(SystemSettingsStartPolicy.lastStartSource(defaults: defaults))
    }

    func testStartInAppNoticeIsThrottled() {
        let start = Date(timeIntervalSince1970: 1_800_000_000)
        XCTAssertTrue(ConnectionNotice.claimStartInAppNotice(defaults: defaults, now: start))
        XCTAssertFalse(ConnectionNotice.claimStartInAppNotice(defaults: defaults, now: start.addingTimeInterval(10)))
        XCTAssertFalse(ConnectionNotice.claimStartInAppNotice(
            defaults: defaults, now: start.addingTimeInterval(ConnectionNotice.startInAppNoticeInterval - 1)
        ))
        XCTAssertTrue(ConnectionNotice.claimStartInAppNotice(
            defaults: defaults, now: start.addingTimeInterval(ConnectionNotice.startInAppNoticeInterval)
        ))
        // 系统时间被调回去时不会一直不提示。
        XCTAssertTrue(ConnectionNotice.claimStartInAppNotice(defaults: defaults, now: start))
    }

    func testStartInAppNoticeAnswersTheUserAndExplainsWhatToDo() {
        XCTAssertTrue(ConnectionNotice.startInApp(allowed: true).answersUserAction)
        XCTAssertFalse(ConnectionNotice.disconnect(reconnecting: false).answersUserAction)
        XCTAssertFalse(ConnectionNotice.scenario.answersUserAction)

        let allowed = ConnectionNotice.startInApp(allowed: true).payload(chinese: true)
        XCTAssertEqual(allowed.title, "XDial 未连接")
        XCTAssertTrue(allowed.body.contains("请在 XDial 里连接"))
        let disabled = ConnectionNotice.startInApp(allowed: false).payload(chinese: true)
        XCTAssertTrue(disabled.body.contains("允许从系统设置连接"))
        let english = ConnectionNotice.startInApp(allowed: false).payload(chinese: false)
        XCTAssertEqual(english.title, "XDial didn't connect")
        XCTAssertTrue(english.body.contains("Allow connecting from Settings"))
    }

    func testTunnelManagerWithoutProfileHoldsNoSystemSettingsPackage() {
        let manager = TunnelManager()
        XCTAssertTrue(manager.systemSettingsStartAllowed)
        XCTAssertFalse(manager.holdsSystemSettingsStartPackage)
    }
}
