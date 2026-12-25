import Foundation

enum RuleSetRefreshGenerationPolicy {
    static func accepts(expected: Int64, current: Int64) -> Bool {
        expected > 0 && expected == current
    }
}
