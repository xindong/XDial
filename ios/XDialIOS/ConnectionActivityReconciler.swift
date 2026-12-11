@preconcurrency import ActivityKit
import Foundation

struct ConnectionActivitySnapshot {
    var id: String
    var activityState: ActivityState
    var content: XDialConnectionAttributes.ContentState

    var isUpdatable: Bool {
        activityState == .active || activityState == .stale
    }
}

@MainActor
protocol ConnectionActivityClient {
    var activities: [ConnectionActivitySnapshot] { get }
    func update(_ id: String, state: XDialConnectionAttributes.ContentState) async
    func end(_ id: String) async
    func request(state: XDialConnectionAttributes.ContentState, disconnectTitle: String) throws
}

@MainActor
final class ConnectionActivityKitClient: ConnectionActivityClient {
    private var knownActivities: [String: Activity<XDialConnectionAttributes>] = [:]

    var activities: [ConnectionActivitySnapshot] {
        let activities = Activity<XDialConnectionAttributes>.activities
        for activity in activities {
            knownActivities[activity.id] = activity
        }
        let currentIDs = Set(activities.map(\.id))
        let retained = knownActivities.values.filter { !currentIDs.contains($0.id) }
        return (activities + retained).map {
            ConnectionActivitySnapshot(id: $0.id, activityState: $0.activityState, content: $0.content.state)
        }
    }

    func update(_ id: String, state: XDialConnectionAttributes.ContentState) async {
        guard let activity = knownActivities[id],
              activity.activityState == .active || activity.activityState == .stale else { return }
        await activity.update(ActivityContent(state: state, staleDate: state.speedExpiresAt))
    }

    func end(_ id: String) async {
        guard let activity = knownActivities[id] else { return }
        await activity.end(nil, dismissalPolicy: .immediate)
        knownActivities.removeValue(forKey: id)
    }

    func request(state: XDialConnectionAttributes.ContentState, disconnectTitle: String) throws {
        guard ActivityAuthorizationInfo().areActivitiesEnabled else { return }
        let activity = try Activity.request(
            attributes: XDialConnectionAttributes(disconnectTitle: disconnectTitle),
            content: ActivityContent(state: state, staleDate: state.speedExpiresAt),
            pushType: nil
        )
        knownActivities[activity.id] = activity
    }
}

@MainActor
final class ConnectionActivityReconciler {
    struct SpeedSample {
        var rate: TrafficRate
        var connectedAt: Date?
        var sampledAt: Date
    }

    private enum Update {
        case state(force: Bool)
        case speed(SpeedSample)
        case clearSpeed
    }

    private let client: any ConnectionActivityClient
    private let desiredState: () -> XDialConnectionAttributes.ContentState?
    private let isForeground: () -> Bool
    private let shouldSample: () -> Bool
    private let disconnectTitle: () -> String
    private let didReconcile: () -> Void
    private let requestFailed: (Error) -> Void
    private let now: () -> Date
    private var queue: Task<Void, Never>?

    init(
        client: any ConnectionActivityClient,
        desiredState: @escaping () -> XDialConnectionAttributes.ContentState?,
        isForeground: @escaping () -> Bool,
        shouldSample: @escaping () -> Bool,
        disconnectTitle: @escaping () -> String,
        didReconcile: @escaping () -> Void = {},
        requestFailed: @escaping (Error) -> Void = { _ in },
        now: @escaping () -> Date = Date.init
    ) {
        self.client = client
        self.desiredState = desiredState
        self.isForeground = isForeground
        self.shouldSample = shouldSample
        self.disconnectTitle = disconnectTitle
        self.didReconcile = didReconcile
        self.requestFailed = requestFailed
        self.now = now
    }

    @discardableResult
    func sync(force: Bool = false) -> Task<Void, Never> {
        enqueue(.state(force: force))
    }

    @discardableResult
    func updateSpeed(_ sample: SpeedSample) -> Task<Void, Never> {
        enqueue(.speed(sample))
    }

    @discardableResult
    func clearSpeed() -> Task<Void, Never> {
        enqueue(.clearSpeed)
    }

    private func enqueue(_ update: Update) -> Task<Void, Never> {
        let previous = queue
        let task = Task {
            await previous?.value
            await self.reconcile(update)
            self.didReconcile()
        }
        queue = task
        return task
    }

    private func reconcile(_ update: Update) async {
        let activities = client.activities
        let survivorID = activities.first(where: \.isUpdatable)?.id
        for activity in activities where activity.id != survivorID {
            await client.end(activity.id)
        }

        guard var state = desiredState() else {
            for activity in client.activities {
                await client.end(activity.id)
            }
            return
        }
        let current = client.activities.first(where: \.isUpdatable)
        if shouldSample(), let current, state.connectedAt != nil,
           state.connectedAt == current.content.connectedAt {
            let content = current.content.displayed(isStale: current.activityState == .stale, at: now())
            state.downloadBytesPerSecond = content.downloadBytesPerSecond
            state.uploadBytesPerSecond = content.uploadBytesPerSecond
            state.speedSampledAt = content.speedSampledAt
        }

        var force = false
        switch update {
        case .state(let requestedForce):
            force = requestedForce
        case .speed(let sample):
            guard shouldSample(), state.connectedAt != nil, state.connectedAt == sample.connectedAt,
                  now().timeIntervalSince(sample.sampledAt) < XDialConnectionAttributes.ContentState.speedLifetime else { return }
            state.downloadBytesPerSecond = sample.rate.downloadBytesPerSecond
            state.uploadBytesPerSecond = sample.rate.uploadBytesPerSecond
            state.speedSampledAt = sample.sampledAt
        case .clearSpeed:
            guard !shouldSample() else { return }
            state = state.clearingSpeed()
        }

        if let current {
            guard force || current.content != state else { return }
            await client.update(current.id, state: state)
        } else if isForeground() {
            do {
                try client.request(state: state, disconnectTitle: disconnectTitle())
            } catch {
                requestFailed(error)
            }
        }
    }
}
