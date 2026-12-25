import Foundation

enum EngineFatalCleanupPolicy {
    static func cancelBackgroundDownload(
        _ cancellation: ConnectionCancellation?,
        beforeClearing clear: () -> Void
    ) {
        cancellation?.cancel()
        clear()
    }
}
