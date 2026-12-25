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

    func testOnlyALiveSettingsSessionCanFillAMissingOnDemandPackage() throws {
        let saved = anyConnect()
        let preferred = standalone(scenarioID: "office")
        let officeData = try entry(preferred)
        func adopt(
            source: SystemSettingsStartPolicy.StartSource? = .systemSettings,
            connected: Bool = true, stopping: Bool = false, allowed: Bool = true,
            onDemand: OnDemandStartEnvelopeStore.LoadResult = .missing,
            running: String? = "home", settings: OnDemandStartEnvelopeStore.LoadResult? = nil
        ) -> OnDemandStartEnvelope? {
            SystemOnDemandReconnectPolicy.settingsStartEnvelope(
                source: source, connected: connected, stopping: stopping,
                allowed: allowed, onDemand: onDemand, runningScenario: running,
                settings: settings ?? .available(saved), catalogEntry: { _ in officeData }
            )
        }
        XCTAssertEqual(adopt(), saved)
        XCTAssertEqual(adopt(running: "office"), preferred)
        XCTAssertNil(adopt(running: "another-scenario"))
        XCTAssertNil(adopt(running: nil))
        XCTAssertNil(adopt(source: .app))
        XCTAssertNil(adopt(source: .onDemand))
        XCTAssertNil(adopt(source: nil))
        XCTAssertNil(adopt(connected: false))
        XCTAssertNil(adopt(stopping: true))
        XCTAssertNil(adopt(allowed: false))
        XCTAssertNil(adopt(onDemand: .available(preferred)))
        XCTAssertNil(adopt(onDemand: .unavailable(-1)))
        XCTAssertNil(adopt(onDemand: .corrupt))
        XCTAssertNil(adopt(settings: .missing))
        XCTAssertNil(adopt(settings: .corrupt))
        XCTAssertNil(adopt(settings: .unavailable(-1)))
    }

    func testStopMarkLeftFromAnEarlierConnectionDoesNotBlockASettingsStart() {
        let stop = Date(timeIntervalSince1970: 1_000)
        func stale(
            requestedAt: Date? = stop, source: SystemSettingsStartPolicy.StartSource? = .systemSettings,
            connected: Bool = true, connectedDate: Date? = Date(timeIntervalSince1970: 1_060)
        ) -> Bool {
            SystemOnDemandReconnectPolicy.stopRequestBelongsToEarlierSession(
                requestedAt: requestedAt, source: source, connected: connected, connectedDate: connectedDate
            )
        }
        // Suspended across the stop, then started from Settings afterwards.
        XCTAssertTrue(stale())
        // The connection being stopped began before the request: still protected.
        XCTAssertFalse(stale(connectedDate: Date(timeIntervalSince1970: 900)))
        XCTAssertFalse(stale(connectedDate: nil))
        // Only a confirmed, connected Settings session releases the mark.
        XCTAssertFalse(stale(source: .app))
        XCTAssertFalse(stale(source: .onDemand))
        XCTAssertFalse(stale(source: nil))
        XCTAssertFalse(stale(connected: false))
        XCTAssertFalse(stale(requestedAt: nil))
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

    private func entry(_ envelope: OnDemandStartEnvelope) throws -> Data {
        try JSONEncoder().encode(envelope)
    }

    /// 只靠系统设置启动包待命时，目录里其他场景的 AnyConnect 账号只能是已经连接过的：
    /// 与启动包一致，或与目录里该场景原有的条目一致（断开后没改过）。
    func testSettingsCatalogOnlyAdmitsVerifiedAnyConnectAccounts() throws {
        let stored = anyConnect(scenarioID: "home")
        let officeBefore = OnDemandStartEnvelope(
            transport: "anyconnect",
            parameters: ["server": "office.example.com", "username": "staff", "password": "old", "scenario_id": "office"],
            configJSON: "{\"route\":{}}"
        )
        let credentials = SystemSettingsCatalogCredentials(
            stored: stored,
            existingEntries: ["office": try entry(officeBefore), "direct": try entry(standalone())]
        )

        // 不需要账号的场景、与启动包同一个账号的场景照常写入。
        XCTAssertTrue(credentials.admits(entry: try entry(standalone(scenarioID: "travel")), scenarioID: "travel"))
        XCTAssertTrue(credentials.admits(entry: try entry(anyConnect(scenarioID: "lab")), scenarioID: "lab"))
        // 其他场景的账号断开后没改过：保留。改规则不影响。
        let officeRules = OnDemandStartEnvelope(
            transport: "anyconnect", parameters: officeBefore.parameters, configJSON: "{\"route\":{\"final\":\"b\"}}"
        )
        XCTAssertTrue(credentials.admits(entry: try entry(officeRules), scenarioID: "office"))

        // 断开后改了其他场景的密码：还没在 App 里连接验证过，不写进共享钥匙串。
        var changed = officeBefore.parameters
        changed["password"] = "new"
        let officeChanged = OnDemandStartEnvelope(transport: "anyconnect", parameters: changed, configJSON: "{\"route\":{}}")
        XCTAssertFalse(credentials.admits(entry: try entry(officeChanged), scenarioID: "office"))
        // 原有条目属于另一个场景，不能借用；新出现的 AnyConnect 场景也不写。
        XCTAssertFalse(credentials.admits(entry: try entry(officeBefore), scenarioID: "branch"))
        // 原来不需要账号的场景改成需要账号。
        XCTAssertFalse(credentials.admits(entry: try entry(anyConnect(password: "x", scenarioID: "direct")), scenarioID: "direct"))
        // 缺项、解不开的条目不写。
        let missingPassword = OnDemandStartEnvelope(
            transport: "anyconnect", parameters: ["server": "gateway.example.com", "username": "tester"],
            configJSON: "{\"route\":{}}"
        )
        XCTAssertFalse(credentials.admits(entry: try entry(missingPassword), scenarioID: "home"))
        XCTAssertFalse(credentials.admits(entry: Data("not json".utf8), scenarioID: "home"))

        // 当前场景沿用 mayRefresh：账号变了，整份不写、撤销启动包。
        XCTAssertTrue(credentials.admitsHeldScenario(anyConnect(scenarioID: "home")))
        XCTAssertTrue(credentials.admitsHeldScenario(standalone(scenarioID: "home")))
        XCTAssertFalse(credentials.admitsHeldScenario(anyConnect(password: "changed", scenarioID: "home")))
    }

    /// 启动包没有 AnyConnect 账号（上次连的是不需要账号的场景）时，只有断开前目录里已有的账号可以沿用。
    func testSettingsCatalogFromStandalonePackageOnlyKeepsExistingAccounts() throws {
        let office = anyConnect(scenarioID: "office")
        let credentials = SystemSettingsCatalogCredentials(
            stored: standalone(scenarioID: "home"), existingEntries: ["office": try entry(office)]
        )
        XCTAssertTrue(credentials.admits(entry: try entry(office), scenarioID: "office"))
        XCTAssertFalse(credentials.admits(entry: try entry(anyConnect(scenarioID: "lab")), scenarioID: "lab"))
        XCTAssertFalse(credentials.admitsHeldScenario(anyConnect(scenarioID: "home")))

        // 目录为空（例如撤销后清掉了）：任何没验证过的账号都不写。
        let empty = SystemSettingsCatalogCredentials(stored: standalone(scenarioID: "home"), existingEntries: [:])
        XCTAssertFalse(empty.admits(entry: try entry(office), scenarioID: "office"))
        XCTAssertTrue(empty.admits(entry: try entry(standalone(scenarioID: "office")), scenarioID: "office"))
    }

    private func office(password: String, deferred: Bool) -> OnDemandStartEnvelope {
        var parameters = ["server": "office.example.com", "username": "staff", "password": password, "scenario_id": "office"]
        if deferred { parameters["preparation_profile"] = "{\"active_scenario_id\":\"office\"}" }
        return OnDemandStartEnvelope(transport: "anyconnect", parameters: parameters,
                                     configJSON: deferred ? "{}" : "{\"route\":{}}")
    }

    private func settingsCredentials() throws -> SystemSettingsCatalogCredentials {
        SystemSettingsCatalogCredentials(
            stored: anyConnect(scenarioID: "home"),
            existingEntries: ["office": try entry(office(password: "old", deferred: false))]
        )
    }

    /// Greptile #142：只保留系统设置启动包时，非当前 AnyConnect 场景改了账号又缺规则缓存，先进了
    /// 仅供冷启动的条目，再被凭据规则拦下。它要等 App 连接后才补得上，不能算「缺资源下次再补」，
    /// 否则待命刷新永远记不住结果，每次回到前台都重编、重写目录。
    func testWithheldDeferredScenarioDoesNotKeepTheStandbyRefreshRetrying() throws {
        var generation = TunnelManager.ScenarioCatalogGeneration()
        generation.include(anyConnect(scenarioID: "home"), scenarioID: "home", heldScenarioID: "home")
        generation.include(office(password: "new", deferred: true), scenarioID: "office", heldScenarioID: "home")
        XCTAssertNotNil(generation.deferredStarts["office"])

        let admission = generation.admitted(by: try settingsCredentials(), inputCount: 2)
        XCTAssertEqual(Set(admission.entries.keys), ["home"])
        XCTAssertTrue(admission.deferredStarts.isEmpty)
        XCTAssertEqual(admission.withheld, 1)
        XCTAssertFalse(admission.retryLater)

        // 现成条目被拦下同样不算下次再补。
        var ready = TunnelManager.ScenarioCatalogGeneration()
        ready.include(anyConnect(scenarioID: "home"), scenarioID: "home", heldScenarioID: "home")
        ready.include(office(password: "new", deferred: false), scenarioID: "office", heldScenarioID: "home")
        let readyAdmission = ready.admitted(by: try settingsCredentials(), inputCount: 2)
        XCTAssertEqual(readyAdmission.withheld, 1)
        XCTAssertFalse(readyAdmission.retryLater)
    }

    /// 合法缺缓存的场景（账号没改、或不需要账号）单独存在，或与被拦下的场景并存时，仍要下次再试。
    func testLegitimatelyUncachedScenariosStillRetryNextTime() throws {
        // 账号没改、缺缓存：写进仅供冷启动的条目，下次再补。
        var alone = TunnelManager.ScenarioCatalogGeneration()
        alone.include(anyConnect(scenarioID: "home"), scenarioID: "home", heldScenarioID: "home")
        alone.include(office(password: "old", deferred: true), scenarioID: "office", heldScenarioID: "home")
        let aloneAdmission = alone.admitted(by: try settingsCredentials(), inputCount: 2)
        XCTAssertEqual(Set(aloneAdmission.deferredStarts.keys), ["office"])
        XCTAssertEqual(aloneAdmission.withheld, 0)
        XCTAssertTrue(aloneAdmission.retryLater)

        // 被拦下的场景与合法缺缓存的场景并存：拦下的不写，缺缓存的照常延后，整体仍要重试。
        let lab = OnDemandStartEnvelope(
            transport: "standalone",
            parameters: ["scenario_id": "lab", "preparation_profile": "{\"active_scenario_id\":\"lab\"}"],
            configJSON: "{}"
        )
        var mixed = TunnelManager.ScenarioCatalogGeneration()
        mixed.include(anyConnect(scenarioID: "home"), scenarioID: "home", heldScenarioID: "home")
        mixed.include(office(password: "new", deferred: true), scenarioID: "office", heldScenarioID: "home")
        mixed.include(lab, scenarioID: "lab", heldScenarioID: "home")
        let mixedAdmission = mixed.admitted(by: try settingsCredentials(), inputCount: 3)
        XCTAssertEqual(Set(mixedAdmission.deferredStarts.keys), ["lab"])
        XCTAssertEqual(mixedAdmission.withheld, 1)
        XCTAssertTrue(mixedAdmission.retryLater)

        // 当前场景自己缺缓存（只进主启动项）、或有场景没生成出来：仍要重试。
        var heldUncached = TunnelManager.ScenarioCatalogGeneration()
        heldUncached.include(office(password: "new", deferred: true), scenarioID: "office", heldScenarioID: "home")
        let heldDeferred = OnDemandStartEnvelope(
            transport: "anyconnect",
            parameters: anyConnect(scenarioID: "home").parameters.merging(
                ["preparation_profile": "{\"active_scenario_id\":\"home\"}"]) { _, new in new },
            configJSON: "{}"
        )
        heldUncached.include(heldDeferred, scenarioID: "home", heldScenarioID: "home")
        XCTAssertTrue(heldUncached.admitted(by: try settingsCredentials(), inputCount: 2).retryLater)
        XCTAssertTrue(alone.admitted(by: try settingsCredentials(), inputCount: 3).retryLater)
    }

    /// 有按需启动包（credentials 为 nil）时沿用原规则：不过滤，账号改了的延后条目照常写入并下次再补。
    func testOnDemandCatalogKeepsUnfilteredSemantics() throws {
        var generation = TunnelManager.ScenarioCatalogGeneration()
        generation.include(anyConnect(scenarioID: "home"), scenarioID: "home", heldScenarioID: "home")
        generation.include(office(password: "new", deferred: true), scenarioID: "office", heldScenarioID: "home")
        let admission = generation.admitted(by: nil, inputCount: 2)
        XCTAssertEqual(Set(admission.deferredStarts.keys), ["office"])
        XCTAssertEqual(admission.withheld, 0)
        XCTAssertTrue(admission.retryLater)
    }

    /// 非临时失败撤销了系统设置启动包：没有按需启动包时清掉目录；按需重连还在用，或钥匙串读不了时保留。
    func testRevokedSettingsPackageClearsCatalogOnlyWithoutOnDemandPackage() {
        XCTAssertTrue(SystemSettingsStartPolicy.shouldClearCatalogAfterRevoke(onDemand: .missing))
        XCTAssertFalse(SystemSettingsStartPolicy.shouldClearCatalogAfterRevoke(onDemand: .available(standalone())))
        XCTAssertFalse(SystemSettingsStartPolicy.shouldClearCatalogAfterRevoke(onDemand: .unavailable(errSecInteractionNotAllowed)))
        XCTAssertFalse(SystemSettingsStartPolicy.shouldClearCatalogAfterRevoke(onDemand: .corrupt))
    }

    func testAnyConnectCredentialsAreReadOnlyWhenComplete() {
        XCTAssertEqual(SystemSettingsStartPolicy.anyConnectCredentials(of: anyConnect()),
                       ["server": "gateway.example.com", "username": "tester", "password": "secret"])
        XCTAssertNil(SystemSettingsStartPolicy.anyConnectCredentials(of: standalone()))
        XCTAssertNil(SystemSettingsStartPolicy.anyConnectCredentials(of: anyConnect(password: "")))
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

    func testColdStartDefersCatalogCleanupUntilVPNStatusIsLoaded() {
        XCTAssertFalse(TunnelManager.shouldClearSystemSettingsCatalog(
            preferencesLoaded: false,
            tunnelStatus: nil,
            systemOnDemandActive: false
        ))
        XCTAssertFalse(TunnelManager.shouldClearSystemSettingsCatalog(
            preferencesLoaded: true,
            tunnelStatus: .connected,
            systemOnDemandActive: false
        ))
        XCTAssertFalse(TunnelManager.shouldClearSystemSettingsCatalog(
            preferencesLoaded: true,
            tunnelStatus: .disconnected,
            systemOnDemandActive: true
        ))
        XCTAssertTrue(TunnelManager.shouldClearSystemSettingsCatalog(
            preferencesLoaded: true,
            tunnelStatus: .disconnected,
            systemOnDemandActive: false
        ))
    }
}
