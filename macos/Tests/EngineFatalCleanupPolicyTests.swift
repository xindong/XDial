import XCTest

final class EngineFatalCleanupPolicyTests: XCTestCase {
    func testBackgroundDownloadIsCancelledBeforeRuntimeReferenceIsCleared() {
        let cancellation = ConnectionCancellation()
        var observedCancellation = false
        EngineFatalCleanupPolicy.cancelBackgroundDownload(cancellation) {
            observedCancellation = cancellation.isCancelled
        }
        XCTAssertTrue(observedCancellation)
        XCTAssertNil(cancellation.fatalFailure)
    }

    func testFatalCancellationPreservesFailureForStartupObservers() {
        let cancellation = ConnectionCancellation()
        let failure = ConnectionRuntimeFailure(
            code: "data-plane-failed",
            message: "engine stopped",
            taskID: ConnectionRuntimeFailure.dataPlaneTaskID,
            evidence: nil
        )

        EngineFatalCleanupPolicy.cancelBackgroundDownload(
            cancellation,
            fatalFailure: failure
        ) {}

        XCTAssertTrue(cancellation.isCancelled)
        XCTAssertEqual(cancellation.fatalFailure?.code, failure.code)
        XCTAssertEqual(cancellation.fatalFailure?.message, failure.message)
        XCTAssertEqual(cancellation.snapshot.fatalFailure?.code, failure.code)
        XCTAssertTrue(cancellation.snapshot.isCancelled)
    }
}
