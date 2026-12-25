import XCTest

final class RuleSetRefreshGenerationPolicyTests: XCTestCase {
    func testOnlyTheCapturedConnectionGenerationIsAccepted() {
        XCTAssertTrue(RuleSetRefreshGenerationPolicy.accepts(expected: 7, current: 7))
        XCTAssertFalse(RuleSetRefreshGenerationPolicy.accepts(expected: 7, current: 8))
        XCTAssertFalse(RuleSetRefreshGenerationPolicy.accepts(expected: 0, current: 0))
    }

    func testQueuedRefreshIsRejectedAfterTheConnectionSwitches() {
        let queuedGeneration: Int64 = 7
        let switchedGeneration: Int64 = 8

        XCTAssertFalse(
            RuleSetRefreshGenerationPolicy.accepts(
                expected: queuedGeneration,
                current: switchedGeneration
            )
        )
    }
}
