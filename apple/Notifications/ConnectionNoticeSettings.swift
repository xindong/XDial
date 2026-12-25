import SwiftUI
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

final class ConnectionNoticePresenter: NSObject, UNUserNotificationCenterDelegate {
    @MainActor static let shared = ConnectionNoticePresenter()

    func userNotificationCenter(_ center: UNUserNotificationCenter,
                                willPresent notification: UNNotification) async -> UNNotificationPresentationOptions {
        [.banner, .list]
    }
}

struct ConnectionNoticeSettings: View {
    let chinese: Bool
    var onChange: (() -> Void)? = nil
    @AppStorage(ConnectionNotice.disconnectPreferenceKey, store: ConnectionNotice.preferences) private var disconnect = false
    @AppStorage(ConnectionNotice.scenarioPreferenceKey, store: ConnectionNotice.preferences) private var scenario = false
    #if os(macOS)
    @AppStorage(ConnectionNotice.networkPreferenceKey, store: ConnectionNotice.preferences) private var network = false
    #else
    private let network = false
    #endif
    @Environment(\.scenePhase) private var scenePhase
    @State private var denied = false
    @State private var requestFailed = false

    private var hasEnabledPreference: Bool {
        disconnect || scenario || network
    }

    var body: some View {
        Toggle(
            chinese ? "意外断线与重连时通知" : "Notify on unexpected disconnect and reconnect",
            isOn: Binding(get: { disconnect }, set: {
                ConnectionNotice.setDisconnectEnabled($0)
                onChange?()
            })
        )
            .task(id: scenePhase) {
                let status = await UNUserNotificationCenter.current().notificationSettings().authorizationStatus
                denied = ConnectionNoticeAuthorization.isDenied(status)
                // A preference may arrive from iCloud before this device has
                // ever requested notification permission. Reconcile it when
                // the settings page becomes active instead of leaving a
                // misleading enabled toggle with no delivery capability.
                if ConnectionNoticeAuthorization.shouldRequestPermission(
                    status: status,
                    hasEnabledPreference: hasEnabledPreference
                ) {
                    requestPermission()
                }
            }
            .onChange(of: disconnect) { _, enabled in
                if enabled {
                    requestPermission()
                }
            }
        #if os(macOS)
        Text(chinese
            ? "当前场景正在使用的所有线路连续测速失败时也会通知。"
            : "Also notify when all active lines in the current scenario fail repeated latency tests.")
            .font(.footnote)
            .foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
        #endif
        Toggle(
            chinese ? "场景切换时通知" : "Notify on scenario change",
            isOn: Binding(get: { scenario }, set: {
                scenario = $0
                onChange?()
            })
        )
            .onChange(of: scenario) { _, enabled in
                if enabled { requestPermission() }
            }
        #if os(macOS)
        Toggle(
            chinese ? "网络变化时通知" : "Notify on network change",
            isOn: Binding(get: { network }, set: {
                network = $0
                onChange?()
            })
        )
            .onChange(of: network) { _, enabled in
                if enabled { requestPermission() }
            }
        #endif
        if disconnect || scenario || network {
            if denied {
                Text(chinese ? "请在系统通知设置中允许 XDial 发送通知。" : "Allow XDial in system notification settings.")
                    .font(.footnote)
            } else if requestFailed {
                Text(chinese ? "请求通知权限失败，请在系统设置中检查通知权限。" : "Couldn't request permission. Check system notification settings.")
                    .font(.footnote)
            }
        }

    }

    private func requestPermission() {
        Task {
            do {
                let granted = try await UNUserNotificationCenter.current().requestAuthorization(options: [.alert])
                denied = !granted
                requestFailed = false
            } catch {
                requestFailed = true
            }
        }
    }
}
