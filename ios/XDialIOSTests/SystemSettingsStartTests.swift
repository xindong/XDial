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

    /// App 用配置 A 连上 → 从系统设置断开 → 在 App 里把同一个场景改成配置 B → 从系统开关以 B 连上、
    /// 自检通过：App 内存里还留着 A，不能写回钥匙串，下次系统开关仍按 B 连接。
    func testSettingsReconnectAfterEditingKeepsTheRefreshedPackage() {
        let configA = OnDemandStartEnvelope(
            transport: "standalone",
            parameters: ["scenario_id": "office"],
            configJSON: "{\"route\":{\"final\":\"a\"}}"
        )
        let configB = OnDemandStartEnvelope(
            transport: "standalone",
            parameters: ["scenario_id": "office"],
            configJSON: "{\"route\":{\"final\":\"b\"}}"
        )
        var keychain: OnDemandStartEnvelope?
        var pending = PendingSystemSettingsStart()
        // 同 TunnelManager.retainSystemSettingsStartIfReady：自检通过（或保留连接）时调用。
        func acceptanceSettled() {
            if let envelope = pending.envelope(
                forRunningAppAttempt: SystemSettingsStartPolicy.runningAppStartAttemptID(defaults: defaults)
            ) {
                keychain = envelope
            }
        }

        // 1. App 里用配置 A 连接：生成配置、发出连接，扩展记下这次连接，自检通过后保存。
        pending.prepare(configA)
        pending.bind(attemptID: "app-attempt-a")
        SystemSettingsStartPolicy.recordStartSource(.app, attemptID: "app-attempt-a", defaults: defaults)
        acceptanceSettled()
        XCTAssertEqual(keychain, configA)

        // 2. 从「设置 › VPN」断开：App 只收到状态通知，内存里的待保存包还在。
        XCTAssertEqual(pending.envelope, configA)

        // 3. 回到 App 把同一个场景改成配置 B：隧道没在运行，refreshHeldStartPackages 刷新钥匙串。
        XCTAssertTrue(SystemSettingsStartPolicy.mayRefresh(stored: try XCTUnwrap(keychain), with: configB))
        keychain = configB

        // 4. 从系统开关连接：扩展读钥匙串里的 B，记下来源，不带 App 的 attemptID。
        XCTAssertEqual(keychain, configB)
        SystemSettingsStartPolicy.recordStartSource(.systemSettings, defaults: defaults)
        XCTAssertNil(SystemSettingsStartPolicy.runningAppStartAttemptID(defaults: defaults))

        // 5. 自检通过：运行中的隧道不是 App 那次连接拉起的，A 不写回。
        acceptanceSettled()

        // 6. 下次系统开关连接仍用配置 B。
        XCTAssertEqual(keychain, configB)
    }

    func testOnlyTheRunningAppAttemptsPackageIsSaved() {
        let first = standalone(scenarioID: "office")
        let switched = standalone(scenarioID: "home")
        var pending = PendingSystemSettingsStart()

        // 配置已生成但连接还没发出：不保存。
        pending.prepare(first)
        SystemSettingsStartPolicy.recordStartSource(.app, attemptID: "attempt-1", defaults: defaults)
        XCTAssertNil(pending.envelope(forRunningAppAttempt: "attempt-1"))
        pending.bind(attemptID: "")
        XCTAssertNil(pending.attemptID)

        pending.bind(attemptID: "attempt-1")
        XCTAssertEqual(SystemSettingsStartPolicy.runningAppStartAttemptID(defaults: defaults), "attempt-1")
        XCTAssertEqual(pending.envelope(forRunningAppAttempt: "attempt-1"), first)
        // 这次连接里切换场景：换成新场景的包，仍属于同一次连接。
        pending.replaceEnvelope(switched)
        XCTAssertEqual(pending.envelope(forRunningAppAttempt: "attempt-1"), switched)

        // 运行中的隧道是另一次连接拉起的（App 的另一次连接、按需重连、系统开关）：不保存。
        XCTAssertNil(pending.envelope(forRunningAppAttempt: "attempt-2"))
        XCTAssertNil(pending.envelope(forRunningAppAttempt: nil))
        SystemSettingsStartPolicy.recordStartSource(.onDemand, defaults: defaults)
        XCTAssertNil(SystemSettingsStartPolicy.runningAppStartAttemptID(defaults: defaults))
        // App 发起但没带 attemptID 时也不沿用上一次的记录。
        SystemSettingsStartPolicy.recordStartSource(.app, attemptID: "attempt-3", defaults: defaults)
        SystemSettingsStartPolicy.recordStartSource(.app, defaults: defaults)
        XCTAssertNil(SystemSettingsStartPolicy.runningAppStartAttemptID(defaults: defaults))

        // 连接结束（断开、启动失败、超时）后清掉；没有待保存包时切换场景不会凭空补上。
        pending.clear()
        XCTAssertNil(pending.envelope(forRunningAppAttempt: "attempt-1"))
        pending.replaceEnvelope(switched)
        XCTAssertNil(pending.envelope)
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
