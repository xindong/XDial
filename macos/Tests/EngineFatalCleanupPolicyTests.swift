import XCTest

final class EngineFatalCleanupPolicyTests: XCTestCase {
    func testBackgroundDownloadIsCancelledBeforeRuntimeReferenceIsCleared() {
        let cancellation = ConnectionCancellation()
        var observedCancellation = false
        EngineFatalCleanupPolicy.cancelBackgroundDownload(cancellation) {
            observedCancellation = cancellation.isCancelled
        }
        XCTAssertTrue(observedCancellation)
    }
}
