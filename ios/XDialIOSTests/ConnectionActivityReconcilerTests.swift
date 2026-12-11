import ActivityKit
import XCTest
@testable import XDial

@MainActor
private final class ActivityUpdateGate {
    private var blocked: CheckedContinuation<Void, Never>?
    private var started: CheckedContinuation<Void, Never>?

    func wait() async {
        await withCheckedContinuation { continuation in
            blocked = continuation
            started?.resume()
            started = nil
        }
    }

    func waitUntilBlocked() async {
        guard blocked == nil else { return }
        await withCheckedContinuation { started = $0 }
    }

    func resume() {
        blocked?.resume()
        blocked = nil
    }
}

@MainActor
private final class TestConnectionActivityClient: ConnectionActivityClient {
    var activities: [ConnectionActivitySnapshot] = []
    var updates: [XDialConnectionAttributes.ContentState] = []
    var endedIDs: [String] = []
    var requests: [XDialConnectionAttributes.ContentState] = []
    var beforeUpdate: (() async -> Void)?
    var beforeEnd: (() async -> Void)?
    var failsRequests = false

    func update(_ id: String, state: XDialConnectionAttributes.ContentState) async {
        await beforeUpdate?()
        updates.append(state)
        if let index = activities.firstIndex(where: { $0.id == id }) {
            activities[index].content = state
        }
    }

    func end(_ id: String) async {
        await beforeEnd?()
        endedIDs.append(id)
        activities.removeAll { $0.id == id }
    }

    func request(state: XDialConnectionAttributes.ContentState, disconnectTitle: String) throws {
        if failsRequests { throw NSError(domain: "ConnectionActivityTests", code: 1) }
        requests.append(state)
        activities.append(.init(id: "requested-\(requests.count)", activityState: .active, content: state))
    }
}

@MainActor
private final class ActivityTestEnvironment {
    let client = TestConnectionActivityClient()
    let now = Date(timeIntervalSince1970: 100_000)
    var desired: XDialConnectionAttributes.ContentState? = .init(
        phase: .connected, title: "Connected", scenarioName: "在公司",
        connectedAt: Date(timeIntervalSince1970: 10_000)
    )
    var isForeground = true
    var shouldSample = true

    func makeReconciler() -> ConnectionActivityReconciler {
        ConnectionActivityReconciler(
            client: client,
            desiredState: { self.desired },
            isForeground: { self.isForeground },
            shouldSample: { self.shouldSample },
            disconnectTitle: { "Disconnect" },
            now: { self.now }
        )
    }

    func addActivity(id: String = "current", lifecycle: ActivityState = .active) {
        client.activities.append(.init(id: id, activityState: lifecycle, content: desired!))
    }
}

@MainActor
final class ConnectionActivityReconcilerTests: XCTestCase {
    func testForegroundRefreshRepublishesEvenWhenContentMatches() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity()
        let reconciler = environment.makeReconciler()
        await reconciler.sync().value
        XCTAssertTrue(environment.client.updates.isEmpty)
        await reconciler.sync(force: true).value
        XCTAssertEqual(environment.client.updates, [environment.desired!])
    }

    func testRepairsActualContentEvenWhenDesiredStateHasNotChanged() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity()
        let reconciler = environment.makeReconciler()
        await reconciler.sync().value
        environment.client.activities[0].content.scenarioName = "中国内地"
        environment.client.activities[0].content.connectedAt = Date(timeIntervalSince1970: 1_000)
        await reconciler.sync().value
        XCTAssertEqual(environment.client.activities[0].content, environment.desired)
    }

    func testReplacesEndedAndDismissedActivitiesInForeground() async {
        for lifecycle in [ActivityState.ended, .dismissed] {
            let environment = ActivityTestEnvironment()
            environment.addActivity(lifecycle: lifecycle)
            await environment.makeReconciler().sync().value
            XCTAssertEqual(environment.client.endedIDs, ["current"])
            XCTAssertEqual(environment.client.requests, [environment.desired!])
            XCTAssertTrue(environment.client.updates.isEmpty)
        }
    }

    func testUpdatesStaleActivityWithoutCreatingAnotherOne() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity(lifecycle: .stale)
        environment.client.activities[0].content.scenarioName = "中国内地"
        await environment.makeReconciler().sync().value
        XCTAssertEqual(environment.client.updates, [environment.desired!])
        XCTAssertTrue(environment.client.requests.isEmpty)
        XCTAssertTrue(environment.client.endedIDs.isEmpty)
    }

    func testBackgroundDefersReplacementUntilForeground() async {
        let environment = ActivityTestEnvironment()
        environment.isForeground = false
        environment.addActivity(lifecycle: .ended)
        let reconciler = environment.makeReconciler()
        await reconciler.sync().value
        XCTAssertEqual(environment.client.endedIDs, ["current"])
        XCTAssertTrue(environment.client.requests.isEmpty)
        environment.isForeground = true
        await reconciler.sync(force: true).value
        XCTAssertEqual(environment.client.requests, [environment.desired!])
    }

    func testKeepsOnlyOneUpdatableActivity() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity(id: "ended", lifecycle: .ended)
        environment.addActivity(id: "live")
        environment.addActivity(id: "extra")
        await environment.makeReconciler().sync().value
        XCTAssertEqual(environment.client.activities.map(\.id), ["live"])
        XCTAssertEqual(environment.client.endedIDs, ["ended", "extra"])
        XCTAssertTrue(environment.client.requests.isEmpty)
    }

    func testReadsLatestStateAfterWaitingForTerminalActivityCleanup() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity(lifecycle: .ended)
        let gate = ActivityUpdateGate()
        environment.client.beforeEnd = { await gate.wait() }
        let reconciler = environment.makeReconciler()
        let update = reconciler.sync()
        await gate.waitUntilBlocked()
        environment.desired?.scenarioName = "新场景"
        gate.resume()
        await update.value
        XCTAssertEqual(environment.client.requests.first?.scenarioName, "新场景")
    }

    func testSerializesPendingUpdatesAndReadsLatestDesiredState() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity()
        environment.client.activities[0].content.scenarioName = "旧场景"
        environment.desired?.scenarioName = "中国内地"
        let gate = ActivityUpdateGate()
        environment.client.beforeUpdate = { await gate.wait() }
        let reconciler = environment.makeReconciler()
        let first = reconciler.sync()
        await gate.waitUntilBlocked()
        environment.desired?.scenarioName = "国内"
        let queued = reconciler.sync()
        environment.desired?.scenarioName = "在公司"
        environment.client.beforeUpdate = nil
        gate.resume()
        await first.value
        await queued.value
        XCTAssertEqual(environment.client.updates.map(\.scenarioName), ["中国内地", "在公司"])
        XCTAssertEqual(environment.client.activities[0].content.scenarioName, "在公司")
    }

    func testSpeedSampleUsesLatestScenarioInsteadOfActivitySnapshot() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity()
        environment.client.activities[0].content.scenarioName = "中国内地"
        let reconciler = environment.makeReconciler()
        await reconciler.updateSpeed(.init(
            rate: .init(downloadBytesPerSecond: 2_000, uploadBytesPerSecond: 3_000),
            connectedAt: environment.desired?.connectedAt, sampledAt: environment.now
        )).value
        let content = environment.client.activities[0].content
        XCTAssertEqual(content.scenarioName, "在公司")
        XCTAssertEqual(content.downloadBytesPerSecond, 2_000)
        XCTAssertEqual(content.connectedAt, environment.desired?.connectedAt)
    }

    func testDropsSamplesFromPreviousConnectionOrExpiredQueue() async {
        for usesPreviousConnection in [true, false] {
            let environment = ActivityTestEnvironment()
            environment.addActivity()
            let reconciler = environment.makeReconciler()
            await reconciler.updateSpeed(.init(
                rate: .init(downloadBytesPerSecond: 2_000, uploadBytesPerSecond: 3_000),
                connectedAt: usesPreviousConnection ? Date(timeIntervalSince1970: 1) : environment.desired?.connectedAt,
                sampledAt: usesPreviousConnection ? environment.now : environment.now.addingTimeInterval(-6)
            )).value
            XCTAssertTrue(environment.client.updates.isEmpty)
        }
    }

    func testPreservesFreshSpeedOnlyForSameConnection() async {
        for sameConnection in [true, false] {
            let environment = ActivityTestEnvironment()
            environment.addActivity()
            environment.client.activities[0].content.downloadBytesPerSecond = 2_000
            environment.client.activities[0].content.speedSampledAt = environment.now
            if !sameConnection {
                environment.client.activities[0].content.connectedAt = Date(timeIntervalSince1970: 1)
            }
            await environment.makeReconciler().sync(force: true).value
            XCTAssertEqual(environment.client.activities[0].content.downloadBytesPerSecond, sameConnection ? 2_000 : nil)
        }
    }

    func testClearingSpeedDoesNotRestoreOldScenario() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity()
        environment.client.activities[0].content.scenarioName = "中国内地"
        environment.client.activities[0].content.downloadBytesPerSecond = 2_000
        environment.client.activities[0].content.speedSampledAt = environment.now
        environment.shouldSample = false
        await environment.makeReconciler().clearSpeed().value
        XCTAssertEqual(environment.client.activities[0].content, environment.desired)
    }

    func testQueuedClearDoesNotEraseResumedSampling() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity()
        environment.client.activities[0].content.downloadBytesPerSecond = 2_000
        environment.client.activities[0].content.speedSampledAt = environment.now
        await environment.makeReconciler().clearSpeed().value
        XCTAssertTrue(environment.client.updates.isEmpty)
    }

    func testDisabledOrDisconnectedStateRemovesAllActivities() async {
        let environment = ActivityTestEnvironment()
        environment.addActivity()
        environment.addActivity(id: "ended", lifecycle: .ended)
        environment.desired = nil
        await environment.makeReconciler().sync(force: true).value
        XCTAssertTrue(environment.client.activities.isEmpty)
        XCTAssertTrue(environment.client.requests.isEmpty)
    }

    func testFailedRequestIsRetriedOnNextForegroundReconciliation() async {
        let environment = ActivityTestEnvironment()
        let reconciler = environment.makeReconciler()
        environment.client.failsRequests = true
        await reconciler.sync(force: true).value
        XCTAssertTrue(environment.client.requests.isEmpty)
        environment.client.failsRequests = false
        await reconciler.sync(force: true).value
        XCTAssertEqual(environment.client.requests, [environment.desired!])
    }
}
