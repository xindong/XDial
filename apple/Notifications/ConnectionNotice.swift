import Foundation
import UserNotifications

enum ConnectionNoticeAuthorization {
    static func shouldRequestPermission(
        status: UNAuthorizationStatus,
        hasEnabledPreference: Bool
    ) -> Bool {
        hasEnabledPreference && status == .notDetermined
    }

    static func isDenied(_ status: UNAuthorizationStatus) -> Bool {
        status == .denied
    }
}
import UserNotifications

#if os(iOS)
import NetworkExtension
#endif

enum ConnectionNotice: Equatable {
    case disconnect(reconnecting: Bool)
    case reconnected
    case configurationDisabled
    case scenario

    #if os(macOS)
    case lineProbesFailed
    case network(available: Bool)
    static let networkPreferenceKey = "xdial.notify.network"
    #endif

    #if os(iOS)
    /// 用户在系统「设置 › VPN」里打开开关，但扩展没有可用的启动包（从没在 App 里连接成功过，
    /// 或关闭了「允许从系统设置连接」）。allowed 为当时这项设置的值。
    case startInApp(allowed: Bool)
    #endif

    static let disconnectPreferenceKey = "xdial.notify.disconnect"
    static let scenarioPreferenceKey = "xdial.notify.scenario"
    static let pendingReconnectKey = "xdial.notify.pendingReconnect"
    private static let disconnectPreferenceEpochKey = "xdial.notify.disconnectEpoch"

    var preferenceKey: String {
        switch self {
        case .disconnect, .reconnected, .configurationDisabled: Self.disconnectPreferenceKey
        case .scenario: Self.scenarioPreferenceKey
        #if os(macOS)
        case .lineProbesFailed: Self.disconnectPreferenceKey
        case .network: Self.networkPreferenceKey
        #endif
        #if os(iOS)
        case .startInApp: Self.disconnectPreferenceKey
        #endif
        }
    }

    /// 直接回应用户刚做的操作，不受通知偏好开关控制（仍需要系统通知授权）。
    var answersUserAction: Bool {
        #if os(iOS)
        if case .startInApp = self { return true }
        #endif
        return false
    }

    struct Payload: Equatable {
        let title: String
        let body: String
    }

    #if os(iOS)
    static func forTunnelStop(
        _ reason: NEProviderStopReason,
        wasRunning: Bool,
        appRequestedStop: @autoclosure () -> Bool,
        reconnecting: @autoclosure () -> Bool = false
    ) -> Self? {
        guard wasRunning, !appRequestedStop() else { return nil }
        switch reason {
        case .configurationDisabled: return .configurationDisabled
        case .providerFailed, .noNetworkAvailable, .unrecoverableNetworkChange,
             .connectionFailed, .internalError, .idleTimeout:
            return .disconnect(reconnecting: reconnecting())
        default: return nil
        }
    }
    #endif

    enum Submission: String { case submitted, disabled, failed }

    static var preferences: UserDefaults {
        #if os(iOS)
        UserDefaults(suiteName: XDialIdentity.appGroup)!
        #else
        xdialDefaults
        #endif
    }

    static func isDisconnectEnabled(defaults: UserDefaults = Self.preferences) -> Bool {
        defaults.bool(forKey: disconnectPreferenceKey)
    }

    static func setDisconnectEnabled(_ enabled: Bool, defaults: UserDefaults = Self.preferences) {
        defaults.set(enabled, forKey: disconnectPreferenceKey)
        if !enabled {
            defaults.set(UUID().uuidString, forKey: disconnectPreferenceEpochKey)
            clearPendingReconnect(defaults: defaults)
        }
    }

    static func disconnectPreferenceEpoch(defaults: UserDefaults = Self.preferences) -> String? {
        guard isDisconnectEnabled(defaults: defaults) else { return nil }
        return defaults.string(forKey: disconnectPreferenceEpochKey) ?? ""
    }

    static func markPendingReconnect(sessionID: String, defaults: UserDefaults = Self.preferences) {
        guard let epoch = disconnectPreferenceEpoch(defaults: defaults) else {
            clearPendingReconnect(defaults: defaults)
            return
        }
        defaults.set([sessionID, epoch], forKey: pendingReconnectKey)
    }

    static func clearPendingReconnect(defaults: UserDefaults = Self.preferences) {
        defaults.removeObject(forKey: pendingReconnectKey)
    }

    static func pendingReconnectSession(defaults: UserDefaults = Self.preferences) -> String? {
        guard let pending = defaults.stringArray(forKey: pendingReconnectKey), pending.count == 2,
              disconnectPreferenceEpoch(defaults: defaults) == pending[1] else { return nil }
        return pending[0]
    }

    static func consumePendingReconnect(defaults: UserDefaults = Self.preferences) -> Bool {
        let sessionID = pendingReconnectSession(defaults: defaults)
        clearPendingReconnect(defaults: defaults)
        return sessionID != nil
    }

    func payload(chinese: Bool, scenarioName: String = "") -> Payload {
        switch self {
        #if os(macOS)
        case .lineProbesFailed:
            return Payload(
                title: chinese ? "XDial 线路测速失败" : "XDial line tests failed",
                body: chinese
                    ? "当前场景正在使用的所有线路都已连续测速失败。请检查网络或重试。"
                    : "All active lines in the current scenario failed repeated latency tests. Check your network or try again."
            )
        case let .network(available):
            return Payload(
                title: chinese ? "系统网络已变化" : "Network changed",
                body: available
                    ? (chinese ? "网络可用" : "Network available")
                    : (chinese ? "网络不可用" : "Network unavailable")
            )
        #endif
        case let .disconnect(reconnecting):
            return Payload(
                title: chinese ? "XDial 意外断线" : "XDial disconnected unexpectedly",
                body: reconnecting
                    ? (chinese ? "正在重连…" : "Reconnecting…")
                    : ""
            )
        case .reconnected:
            return Payload(
                title: chinese ? "XDial 已重连" : "XDial reconnected",
                body: scenarioName
            )
        case .configurationDisabled:
            return Payload(
                title: chinese ? "XDial 已断开" : "XDial disconnected",
                body: chinese
                    ? "系统已停用 XDial 的 VPN 配置，流量已停止通过 XDial。"
                    : "The system disabled XDial’s VPN configuration. Traffic is no longer going through XDial."
            )
        case .scenario:
            return Payload(
                title: chinese ? "XDial 场景已切换" : "XDial switched scenarios",
                body: scenarioName
            )
        #if os(iOS)
        case let .startInApp(allowed):
            return Payload(
                title: chinese ? "XDial 未连接" : "XDial didn't connect",
                body: allowed
                    ? (chinese
                        ? "请在 XDial 里连接一次，之后就能用系统设置里的开关连接。"
                        : "Connect once in XDial. After that, the switch in Settings can connect too.")
                    : (chinese
                        ? "「允许从系统设置连接」已关闭，请在 XDial 里连接。"
                        : "“Allow connecting from Settings” is off. Connect in XDial.")
            )
        #endif
        }
    }

    func post(
        scenarioName: String = "",
        identifier: String = UUID().uuidString,
        delay: TimeInterval? = nil,
        completion: @escaping @Sendable (Submission) -> Void = { _ in }
    ) {
        let defaults = Self.preferences
        guard answersUserAction || defaults.bool(forKey: preferenceKey) else { completion(.disabled); return }
        let language = defaults.string(forKey: "xdial.language") ?? Locale.preferredLanguages.first
        let chinese = language?.hasPrefix("zh") == true
        let payload = payload(chinese: chinese, scenarioName: scenarioName)
        let content = UNMutableNotificationContent()
        content.title = payload.title
        content.body = payload.body
        let trigger = delay.map { UNTimeIntervalNotificationTrigger(timeInterval: $0, repeats: false) }
        let request = UNNotificationRequest(identifier: identifier, content: content, trigger: trigger)
        UNUserNotificationCenter.current().add(request) { error in
            if let error {
                NSLog("XDial notification failed: %@", error.localizedDescription)
                completion(.failed)
            } else {
                completion(.submitted)
            }
        }
    }

    #if os(iOS)
    static let foregroundNoticeGracePeriod: TimeInterval = 1

    static let startInAppIdentifier = "xdial.tunnel.start-in-app"
    static let startInAppNoticeKey = "xdial.notify.startInAppAt"
    static let startInAppNoticeInterval: TimeInterval = 300

    /// 「请在 XDial 里连接」在一段时间内只提示一次。包被撤销后系统可能反复冷启动扩展，
    /// 不能每次都弹。返回 true 表示这次可以提示，并记下时间。
    static func claimStartInAppNotice(
        defaults: UserDefaults = Self.preferences,
        now: Date = Date()
    ) -> Bool {
        let last = defaults.double(forKey: startInAppNoticeKey)
        let elapsed = now.timeIntervalSince1970 - last
        guard last <= 0 || elapsed < 0 || elapsed >= startInAppNoticeInterval else { return false }
        defaults.set(now.timeIntervalSince1970, forKey: startInAppNoticeKey)
        return true
    }

    static func tunnelDisconnectIdentifier(sessionID: String) -> String {
        "xdial.tunnel.disconnect.\(sessionID)"
    }
    #endif
}

struct ConnectionReconnectNoticeState: Equatable {
    private var pendingEpoch: String?
    var awaitingReconnect: Bool { pendingEpoch != nil }

    mutating func unexpectedDisconnect(
        willRetryNow: Bool,
        mayRecoverAutomatically: Bool,
        preferenceEpoch: String?
    ) -> ConnectionNotice {
        pendingEpoch = willRetryNow || mayRecoverAutomatically ? preferenceEpoch : nil
        return .disconnect(reconnecting: willRetryNow)
    }

    mutating func automaticReconnectCommitted(preferenceEpoch: String?) -> ConnectionNotice? {
        defer { clear() }
        guard let pendingEpoch, pendingEpoch == preferenceEpoch else { return nil }
        return .reconnected
    }

    mutating func clear() {
        pendingEpoch = nil
    }
}

#if os(iOS)
struct ProviderFailureNoticeIncident {
    let id = UUID()
    let preferenceEpoch: String
    private var systemWillRetry: Bool
    var foregroundWillRetry = false
    private var failureConfirmed = false
    private var recoveredScenarioName: String?

    init(preferenceEpoch: String, systemWillRetry: Bool) {
        self.preferenceEpoch = preferenceEpoch
        self.systemWillRetry = systemWillRetry
    }

    mutating func confirmFailure() -> ConnectionNotice {
        failureConfirmed = true
        return .disconnect(reconnecting: recoveredScenarioName == nil && (systemWillRetry || foregroundWillRetry))
    }

    mutating func recordRecovery(scenarioName: String) {
        guard systemWillRetry || foregroundWillRetry else { return }
        recoveredScenarioName = scenarioName
    }

    mutating func takeRecoveryNotice() -> String? {
        guard failureConfirmed else { return nil }
        defer { recoveredScenarioName = nil }
        return recoveredScenarioName
    }

    mutating func cancelRecovery() {
        systemWillRetry = false
        foregroundWillRetry = false
        recoveredScenarioName = nil
    }
}
#endif
