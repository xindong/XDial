import Foundation

enum EngineFatalCleanupPolicy {
    static func cancelBackgroundDownload(
        _ cancellation: ConnectionCancellation?,
        fatalFailure: ConnectionRuntimeFailure? = nil,
        beforeClearing clear: () -> Void
    ) {
        if let fatalFailure {
            cancellation?.cancel(fatalFailure: fatalFailure)
        } else {
            cancellation?.cancel()
        }
        clear()
    }
}
