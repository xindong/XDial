import Foundation
import Security

struct OnDemandStartEnvelope: Codable, Equatable, Sendable {
    static let currentFormat = "xdial-on-demand-start"
    // v3: acceptance_plan 同时记录所有生成的 Tailscale endpoint readiness；
    // 公网探针只记录适用的显式出口。拒绝旧计划，避免按需恢复漏验 endpoint。
    // v4: a deferred cold-cache preparation profile must never be read as a ready config by older builds.
    static let currentSchemaVersion = 4
    static let maxConfigBytes = 2 * 1024 * 1024
    static let ruleSetRefreshesParameterKey = "rule_set_refreshes"
    static let maxRuleSetRefreshesBytes = 256 * 1024

    /// Decodes a serialized array of rule-set refresh requests into individual
    /// JSON objects ready for `Libbox.refreshRuleSet(_:)`.
    static func decodeRuleSetRefreshRequests(_ rawJSON: String?) -> [String] {
        guard let rawJSON,
              !rawJSON.isEmpty,
              rawJSON.utf8.count <= maxRuleSetRefreshesBytes,
              let data = rawJSON.data(using: .utf8),
              let items = try? JSONSerialization.jsonObject(with: data) as? [[String: Any]],
              !items.isEmpty else {
            return []
        }
        let sharedPaths = items.compactMap { $0["active_paths"] as? [String] }.first
        return items.compactMap { source in
            var item = source
            if item["active_paths"] == nil, let sharedPaths {
                item["active_paths"] = sharedPaths
            }
            guard JSONSerialization.isValidJSONObject(item),
                  let encoded = try? JSONSerialization.data(withJSONObject: item),
                  let text = String(data: encoded, encoding: .utf8) else {
                return nil
            }
            return text
        }
    }

    /// Returns local file paths referenced by `route.rule_set` entries of `type == "local"`.
    static func localRuleSetPaths(in configJSON: String) -> [String] {
        guard let data = configJSON.data(using: .utf8),
              let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let route = object["route"] as? [String: Any],
              let ruleSets = route["rule_set"] as? [[String: Any]] else {
            return []
        }
        return ruleSets.compactMap { ruleSet in
            guard (ruleSet["type"] as? String) == "local",
                  let path = ruleSet["path"] as? String,
                  !path.isEmpty else {
                return nil
            }
            return path
        }
    }

    /// Whether a start bundle must regenerate its config from `preparationProfile`
    /// before starting sing-box (deferred cold-cache `"{}"`, or a cached local
    /// rule-set file reclaimed from disk such as tvOS purging `Library/Caches`).
    static func needsPreparation(
        configJSON: String,
        preparationProfile: String,
        fileExists: (String) -> Bool = { FileManager.default.fileExists(atPath: $0) }
    ) -> Bool {
        guard !preparationProfile.isEmpty else { return false }
        let trimmed = configJSON.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty || trimmed == "{}" {
            return true
        }
        return localRuleSetPaths(in: trimmed).contains { !fileExists($0) }
    }

    let format: String
    let schemaVersion: Int
    let transport: String
    let parameters: [String: String]
    let configJSON: String

    init(
        transport: String,
        parameters: [String: String],
        configJSON: String
    ) {
        format = Self.currentFormat
        schemaVersion = Self.currentSchemaVersion
        self.transport = transport
        self.parameters = parameters
        self.configJSON = configJSON
    }

    enum CodingKeys: String, CodingKey {
        case format
        case schemaVersion = "schema_version"
        case transport
        case parameters
        case configJSON = "config_json"
    }

    var isValid: Bool {
        format == Self.currentFormat
            && schemaVersion == Self.currentSchemaVersion
            && !transport.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && !configJSON.isEmpty
            && configJSON.utf8.count <= Self.maxConfigBytes
            && (parameters["preparation_profile"]?.utf8.count ?? 0) <= Self.maxConfigBytes
    }
}

enum OnDemandStartEnvelopeFailurePolicy {
    static func shouldClear(
        startedFromSecureEnvelope: Bool,
        startupStage: String
    ) -> Bool {
        startedFromSecureEnvelope && !isTransient(stage: startupStage)
    }

    static func isTransient(stage: String?) -> Bool {
        switch stage {
        case "preparation_network_unavailable",
             "underlay_interface_failed",
             "engine_network_unavailable",
             "remote_address_lookup_unavailable",
             "network_settings_failed",
             "dns_settings_failed",
             "tun_unavailable",
             "engine_create_failed",
             "engine_disconnected",
             "tunnel_dns_missing":
            return true
        default:
            return false
        }
    }

    static func shouldClearPendingEnvelopeAfterAsyncFailure(
        hasPendingEnvelope: Bool,
        startupStage: String?
    ) -> Bool {
        hasPendingEnvelope && !isTransient(stage: startupStage)
    }
}

/// Records in the shared App Group when iOS/tvOS terminated an active tunnel
/// specifically for an application update (`NEProviderStopReason.appUpdate`),
/// so the host app can immediately self-heal and refresh the On-Demand
/// envelope if the system did not bring the tunnel back up yet.
enum AppUpdateRecoveryMarker {
    static let key = "xdial.app-update-interrupted.at"
    static let defaultMaxAge: TimeInterval = 7 * 24 * 3600

    static func recordInterrupted(
        defaults: UserDefaults?,
        now: Date = Date()
    ) {
        defaults?.set(now.timeIntervalSince1970, forKey: key)
        defaults?.synchronize()
    }

    static func clear(defaults: UserDefaults?) {
        defaults?.removeObject(forKey: key)
        defaults?.synchronize()
    }

    static func isPending(
        defaults: UserDefaults?,
        now: Date = Date(),
        maxAge: TimeInterval = defaultMaxAge
    ) -> Bool {
        guard let timestamp = defaults?.object(forKey: key) as? Double,
              timestamp > 0
        else {
            return false
        }
        let age = now.timeIntervalSince1970 - timestamp
        return age >= -60 && age <= maxAge
    }
}

enum OnDemandManualStartContract {
    static func isComplete(
        configJSON: String?,
        usesAnyConnect: Bool?,
        server: String?,
        username: String?,
        password: String?
    ) -> Bool {
        guard let configJSON, !configJSON.isEmpty, let usesAnyConnect else {
            return false
        }
        guard usesAnyConnect else { return true }
        return [server, username, password].allSatisfy {
            guard let value = $0 else { return false }
            return !value.isEmpty
        }
    }
}

final class OneShotNetworkSettingsResult: @unchecked Sendable {
    private let lock = NSLock()
    private var completed = false
    private var error: Error?

    @discardableResult
    func finish(_ error: Error?) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        guard !completed else { return false }
        completed = true
        self.error = error
        return true
    }

    func snapshot() -> (completed: Bool, error: Error?) {
        lock.lock()
        defer { lock.unlock() }
        return (completed, error)
    }
}

enum OnDemandStartEnvelopeStore {
    enum LoadResult: Equatable {
        case missing
        case available(OnDemandStartEnvelope)
        case unavailable(OSStatus)
        case corrupt
    }

    /// 两份启动包共用同一服务、共享访问组和访问级别（首次解锁后、仅限本机），
    /// 只按用途分开存放，生命周期互不影响。
    enum Slot: Sendable, CaseIterable {
        /// 「换网络后自动连回」：存在即代表系统接管意图，手动断开、关闭开关时撤销。
        case onDemand
        /// iOS「设置 › VPN」里的开关：在 App 里连接成功后保留，手动断开不撤销；
        /// 只供用户从系统开关发起的冷启动使用，本身不开启按需规则。
        case systemSettings

        var account: String {
            switch self {
            case .onDemand: "start-envelope-v1"
            case .systemSettings: "system-settings-start-v1"
            }
        }
    }

    private static let infoKey = "XDialSharedKeychainAccessGroup"
    private static let productionAccessGroup = "UVZM439VGU.com.kafeifei.xdial.shared"
    private static let service = "com.kafeifei.xdial.on-demand"

    static func load(_ slot: Slot = .onDemand, bundle: Bundle = .main) -> LoadResult {
        guard let accessGroup = accessGroup(bundle: bundle) else {
            return .unavailable(errSecMissingEntitlement)
        }
        var query = baseQuery(accessGroup: accessGroup, slot: slot)
        query[kSecReturnData as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne

        var output: AnyObject?
        let status = SecItemCopyMatching(query as CFDictionary, &output)
        if status == errSecItemNotFound { return .missing }
        guard status == errSecSuccess else { return .unavailable(status) }
        guard let data = output as? Data,
              let envelope = try? JSONDecoder().decode(OnDemandStartEnvelope.self, from: data),
              envelope.isValid else {
            return .corrupt
        }
        return .available(envelope)
    }

    @discardableResult
    static func save(
        _ envelope: OnDemandStartEnvelope,
        to slot: Slot = .onDemand,
        bundle: Bundle = .main
    ) -> OSStatus {
        guard envelope.isValid,
              let data = try? JSONEncoder().encode(envelope) else {
            return errSecParam
        }
        guard let accessGroup = accessGroup(bundle: bundle) else {
            return errSecMissingEntitlement
        }

        let query = baseQuery(accessGroup: accessGroup, slot: slot)
        let values: [String: Any] = [
            kSecValueData as String: data,
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
        ]
        let updateStatus = SecItemUpdate(query as CFDictionary, values as CFDictionary)
        if updateStatus == errSecSuccess { return errSecSuccess }
        guard updateStatus == errSecItemNotFound else { return updateStatus }

        var item = query
        item.merge(values) { _, newValue in newValue }
        return SecItemAdd(item as CFDictionary, nil)
    }

    @discardableResult
    static func clear(_ slot: Slot = .onDemand, bundle: Bundle = .main) -> OSStatus {
        guard let accessGroup = accessGroup(bundle: bundle) else {
            return errSecMissingEntitlement
        }
        let status = SecItemDelete(baseQuery(accessGroup: accessGroup, slot: slot) as CFDictionary)
        return status == errSecItemNotFound ? errSecSuccess : status
    }

    private static func accessGroup(bundle: Bundle) -> String? {
        let configured = bundle.object(forInfoDictionaryKey: infoKey) as? String
        let trimmed = configured?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        return !trimmed.isEmpty && !trimmed.contains("$(") ? trimmed : productionAccessGroup
    }

    private static func baseQuery(accessGroup: String, slot: Slot) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: slot.account,
            kSecAttrAccessGroup as String: accessGroup,
        ]
    }
}

/// iOS「设置 › VPN」开关所用启动包的保留规则。
///
/// 包在主 App 里连接成功（自检通过或保留连接）后写入，之后隧道没在运行时随配置刷新，
/// 让系统开关按当前线路和场景连接。它只是一份可启动的配置，不代表连接意图：
/// 手动断开不撤销，也从不开启按需规则。
enum SystemSettingsStartPolicy {
    static let credentialKeys = ["server", "username", "password"]
    /// 「允许从系统设置连接」，默认开启。主 App 同步写进 App Group，扩展只用它选提示文案。
    static let allowedPreferenceKey = "xdial.system-settings-start"

    static func isAllowed(defaults: UserDefaults?) -> Bool {
        defaults?.object(forKey: allowedPreferenceKey) as? Bool ?? true
    }

    /// 扩展记下最近一次启动用的是哪份配置，App 冷启动接上已在运行的隧道时据此恢复自检计划。
    static let startSourceKey = "xdial.tunnel.start-source"
    enum StartSource: String {
        case app
        case onDemand = "on_demand"
        case systemSettings = "system_settings"
    }

    /// 正在运行的隧道由 App 的哪一次连接拉起（App 随启动参数传入的 attemptID）。
    static let startAttemptKey = "xdial.tunnel.start-attempt"

    /// 扩展取到启动配置后记录来源。只有 App 发起的连接带 attemptID；系统开关和按需重连
    /// 拉起时清掉旧记录，App 留着的待保存包就对不上了。
    static func recordStartSource(_ source: StartSource, attemptID: String? = nil, defaults: UserDefaults?) {
        defaults?.set(source.rawValue, forKey: startSourceKey)
        if source == .app, let attemptID, !attemptID.isEmpty {
            defaults?.set(attemptID, forKey: startAttemptKey)
        } else {
            defaults?.removeObject(forKey: startAttemptKey)
        }
    }

    static func lastStartSource(defaults: UserDefaults?) -> StartSource? {
        defaults?.string(forKey: startSourceKey).flatMap(StartSource.init(rawValue:))
    }

    /// 正在运行的隧道若由 App 拉起，返回那次连接的 attemptID；其余来源返回 nil。
    static func runningAppStartAttemptID(defaults: UserDefaults?) -> String? {
        guard lastStartSource(defaults: defaults) == .app else { return nil }
        return defaults?.string(forKey: startAttemptKey)
    }

    /// 刷新时只能沿用已经连接成功过的 AnyConnect 账号。换了服务器、账号或密码
    /// （包括从不需要账号的场景换到需要账号的场景）时不写新包，而是撤销旧包，
    /// 等用户在 App 里用新账号连接成功后再保存。
    static func mayRefresh(
        stored: OnDemandStartEnvelope,
        with candidate: OnDemandStartEnvelope
    ) -> Bool {
        guard stored.isValid, candidate.isValid else { return false }
        guard candidate.transport == "anyconnect" else { return true }
        return stored.transport == "anyconnect"
            && credentialKeys.allSatisfy { stored.parameters[$0] == candidate.parameters[$0] }
    }

    /// 用这份包发起的启动非临时性失败（认证、证书、配置）时，说明保存的账号或配置已经不能用，
    /// 撤销它，免得系统开关反复失败。App 里发起的连接失败不影响这份包：它记录的是上次成功的连接。
    /// 没找到启动包时 startSource 还是上一次的记录，不据此撤销。
    static func shouldRevoke(afterFailureStage stage: String, startSource: StartSource?) -> Bool {
        startSource == .systemSettings
            && stage != "start_bundle_missing"
            && !OnDemandStartEnvelopeFailurePolicy.isTransient(stage: stage)
    }

    /// 撤销了系统设置启动包后，场景目录是否一并清掉。按需启动包还在时目录归按需重连使用，保留；
    /// 钥匙串暂时读不了时无法判断，也保留。
    static func shouldClearCatalogAfterRevoke(onDemand: OnDemandStartEnvelopeStore.LoadResult) -> Bool {
        if case .missing = onDemand { return true }
        return false
    }

    /// 启动包里的 AnyConnect 账号（服务器、用户名、密码）；不是 AnyConnect 或缺项时为 nil。
    static func anyConnectCredentials(of envelope: OnDemandStartEnvelope) -> [String: String]? {
        guard envelope.transport == "anyconnect" else { return nil }
        var credentials: [String: String] = [:]
        for key in credentialKeys {
            guard let value = envelope.parameters[key], !value.isEmpty else { return nil }
            credentials[key] = value
        }
        return credentials
    }
}

/// 只靠系统设置启动包待命（没有按需重连、隧道没在运行）时，场景目录里 AnyConnect 账号的核对规则。
///
/// 场景目录和启动包一样存在共享钥匙串里，系统开关冷启动后扩展会按 Wi-Fi、地点换用其中的场景。
/// 断开后在 App 里改过、还没连接验证过的账号不能借这次刷新写进共享钥匙串：
/// - 当前场景沿用 `mayRefresh`：账号必须与系统设置启动包一致，否则撤销启动包并清掉目录；
/// - 其他场景的 AnyConnect 条目只收账号与启动包一致，或与目录里该场景原有条目一致（断开后没改过）的，
///   其余这次不写入，等用户在 App 里连接后由运行中的目录补上。
struct SystemSettingsCatalogCredentials: Sendable {
    private let stored: OnDemandStartEnvelope
    private let verified: [String: String]?
    private let existing: [String: [String: String]]

    /// existingEntries：目录里现有的条目（含仅供冷启动的条目），场景 ID → 启动包原文。
    init(stored: OnDemandStartEnvelope, existingEntries: [String: Data]) {
        self.stored = stored
        verified = SystemSettingsStartPolicy.anyConnectCredentials(of: stored)
        var existing: [String: [String: String]] = [:]
        for (scenarioID, data) in existingEntries {
            guard let envelope = try? JSONDecoder().decode(OnDemandStartEnvelope.self, from: data),
                  let credentials = SystemSettingsStartPolicy.anyConnectCredentials(of: envelope) else { continue }
            existing[scenarioID] = credentials
        }
        self.existing = existing
    }

    /// 当前场景（系统开关直接用它的包）的新包能否替换系统设置启动包。
    func admitsHeldScenario(_ envelope: OnDemandStartEnvelope) -> Bool {
        SystemSettingsStartPolicy.mayRefresh(stored: stored, with: envelope)
    }

    /// 目录条目能否写入。解不开的条目不写。
    func admits(entry data: Data, scenarioID: String) -> Bool {
        guard let envelope = try? JSONDecoder().decode(OnDemandStartEnvelope.self, from: data),
              envelope.isValid else { return false }
        guard envelope.transport == "anyconnect" else { return true }
        guard let candidate = SystemSettingsStartPolicy.anyConnectCredentials(of: envelope) else { return false }
        return candidate == verified || candidate == existing[scenarioID]
    }
}

/// App 里发起的一次连接对应的待保存系统设置启动包。生成配置时记下，发出连接时绑定到
/// 这次连接的 attemptID；只有正在运行的隧道正是这次连接拉起时才写进钥匙串。
/// 用户从系统开关断开、在 App 里改了配置、再从系统开关连上时，运行中的隧道不是这次连接，
/// 内存里的旧包不会覆盖断开期间刷新过的包。
struct PendingSystemSettingsStart: Equatable {
    private(set) var envelope: OnDemandStartEnvelope?
    private(set) var attemptID: String?

    /// 生成配置后、发出连接前。
    mutating func prepare(_ envelope: OnDemandStartEnvelope?) {
        self.envelope = envelope
        attemptID = nil
    }

    /// 发出连接时绑定 attemptID。
    mutating func bind(attemptID: String) {
        guard envelope != nil, !attemptID.isEmpty else { return }
        self.attemptID = attemptID
    }

    /// 这次连接里切换了场景：换成新场景的包，仍属于同一次连接。
    mutating func replaceEnvelope(_ envelope: OnDemandStartEnvelope) {
        guard self.envelope != nil else { return }
        self.envelope = envelope
    }

    mutating func clear() {
        envelope = nil
        attemptID = nil
    }

    /// runningAppAttemptID 来自扩展的记录（见 SystemSettingsStartPolicy.runningAppStartAttemptID）。
    /// 正在运行的隧道不是这次连接拉起的（系统开关、按需重连，或 App 后来的另一次连接）时返回 nil。
    func envelope(forRunningAppAttempt runningAppAttemptID: String?) -> OnDemandStartEnvelope? {
        guard let envelope, let attemptID, runningAppAttemptID == attemptID else { return nil }
        return envelope
    }
}
