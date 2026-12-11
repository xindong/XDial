import ActivityKit
import Combine
import Foundation
import UIKit

/// 把连接状态同步到锁屏和灵动岛的实时活动。
///
/// 系统只允许 App 在前台时新建实时活动；后台触发的连接（控制中心、快捷指令）会在
/// 下次回到前台时补上。更新和结束不受这个限制。
@MainActor
final class ConnectionActivityController {
    static let preferenceKey = "xdial.live-activity.enabled"
    static let backgroundSpeedKey = "xdial.live-activity.background-speed"

    private let app: AppState
    private var subscriptions: Set<AnyCancellable> = []
    private var sampler: Task<Void, Never>?
    private var activityObservers: [String: Task<Void, Never>] = [:]
    private lazy var reconciler = ConnectionActivityReconciler(
        client: ConnectionActivityKitClient(),
        desiredState: { [weak self] in self?.desiredState },
        isForeground: { UIApplication.shared.applicationState == .active },
        shouldSample: { [weak self] in self?.shouldSample ?? false },
        disconnectTitle: { [weak self] in self?.app.tr("断开", "Disconnect") ?? "Disconnect" },
        didReconcile: { [weak self] in self?.observeActivities() },
        requestFailed: { appLog("LiveActivity: request failed: \($0.localizedDescription)") }
    )

    /// 用户可以在设置里关掉；默认打开。
    static var isEnabledByUser: Bool {
        get { UserDefaults.standard.object(forKey: preferenceKey) as? Bool ?? true }
        set { UserDefaults.standard.set(newValue, forKey: preferenceKey) }
    }

    init(app: AppState) {
        self.app = app
        app.objectWillChange
            .merge(with: app.engine.objectWillChange)
            .debounce(for: .milliseconds(200), scheduler: DispatchQueue.main)
            .sink { [weak self] _ in self?.sync() }
            .store(in: &subscriptions)
        NotificationCenter.default.publisher(for: UIApplication.didBecomeActiveNotification)
            .sink { [weak self] _ in self?.sync(force: true) }
            .store(in: &subscriptions)
        NotificationCenter.default.publisher(for: UIApplication.didEnterBackgroundNotification)
            .sink { [weak self] _ in self?.sync() }
            .store(in: &subscriptions)
        sync(force: true)
    }

    private var shouldSample: Bool {
        app.isConnected && Self.isEnabledByUser
            && (UIApplication.shared.applicationState != .background
                || UserDefaults.standard.bool(forKey: Self.backgroundSpeedKey))
    }

    /// 退出允许采样的状态时取消整个任务，恢复后用两个新样本计算速率。
    func refreshSampling() {
        guard shouldSample else {
            guard let stopped = sampler else { return }
            stopped.cancel()
            sampler = nil
            reconciler.clearSpeed()
            return
        }
        guard sampler == nil else { return }
        sampler = Task { [weak self] in
            var estimator = TrafficRateEstimator()
            var lastSample: Date?
            var connectionStart: Date?
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(2))
                guard let self, !Task.isCancelled else { return }
                guard self.shouldSample else {
                    self.refreshSampling()
                    return
                }
                let start = self.app.engine.connectedAt
                let totals = await self.app.trafficTotals()
                guard !Task.isCancelled else { return }
                guard self.shouldSample else {
                    self.refreshSampling()
                    return
                }
                let now = Date()
                let interval = lastSample.map { now.timeIntervalSince($0) }
                let continuous = connectionStart == start && interval.map {
                    $0 > 0 && $0 < XDialConnectionAttributes.ContentState.speedLifetime
                } == true
                connectionStart = start
                lastSample = totals == nil ? nil : now
                guard let rate = estimator.update(totals, sampledAt: now), continuous,
                      self.app.engine.connectedAt == start,
                      rate.downloadBytesPerSecond != nil else { continue }
                self.reconciler.updateSpeed(.init(rate: rate, connectedAt: start, sampledAt: now))
            }
        }
    }

    /// 设置里的开关变化后调用。
    func preferenceChanged() {
        sync(force: true)
    }

    private var desiredState: XDialConnectionAttributes.ContentState? {
        guard Self.isEnabledByUser else { return nil }
        let scenario = app.activeScenario?.name ?? ""
        switch app.engine.status {
        case "connecting":
            return .init(phase: .working, title: app.tr("正在连接…", "Connecting…"),
                         scenarioName: scenario, connectedAt: nil)
        case "reconnecting":
            return .init(phase: .working, title: app.tr("正在重连…", "Reconnecting…"),
                         scenarioName: scenario, connectedAt: nil)
        case "action-required":
            return .init(phase: .attention, title: app.tr("需要登录 Tailscale", "Sign-in Required"),
                         scenarioName: scenario, connectedAt: app.engine.connectedAt)
        case "connected":
            let degraded = app.engine.dataPathSummary?.hasPrefix(dataPathDegradedPrefix) ?? false
            // Connection and self-check are separate facts: the title stays the
            // connection state and the check gets its own line.
            let detail: String? = degraded
                ? (app.engine.dataPathRechecking
                    ? app.tr("自检未通过，正在重新检测", "Route check failed · rechecking")
                    : app.tr("线路自检未通过", "Route check didn't pass"))
                : nil
            return .init(
                phase: .connected,
                title: app.tr("已连接", "Connected"),
                scenarioName: scenario,
                connectedAt: app.engine.connectedAt ?? Date(),
                detail: detail
            )
        default:
            return nil
        }
    }

    private func sync(force: Bool = false) {
        refreshSampling()
        reconciler.sync(force: force)
    }

    private func observeActivities() {
        let activities = Activity<XDialConnectionAttributes>.activities
        let activityIDs = Set(activities.map(\.id))
        for id in Array(activityObservers.keys) where !activityIDs.contains(id) {
            activityObservers.removeValue(forKey: id)?.cancel()
        }
        for activity in activities where activityObservers[activity.id] == nil {
            activityObservers[activity.id] = Task { [weak self] in
                for await _ in activity.activityStateUpdates {
                    guard !Task.isCancelled, let self else { return }
                    self.sync()
                }
            }
        }
    }
}
