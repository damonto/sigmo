import Observation

@MainActor @Observable
final class ConnectionReadState {
    private enum Phase { case idle, loading, refreshing }
    private var phase = Phase.idle
    private(set) var failure: BackendFailure?
    var loading: Bool { phase == .loading }
    var inFlight: Bool { phase != .idle }
    @ObservationIgnored private var revision = 0

    func begin(showLoading: Bool) -> Int {
        revision += 1
        phase = showLoading ? .loading : .refreshing
        return revision
    }

    func isCurrent(_ request: Int) -> Bool { revision == request }
    func owns(_ request: Int) -> Bool { inFlight && isCurrent(request) }

    // Only the owner may publish a result or release the loading indicator.
    // A write can invalidate the request during either network operation.
    func perform<Value: Sendable>(
        _ request: Int, in scope: ProfileConnectionScope, refreshModem: Bool,
        fetch: @escaping @Sendable (BackendAPI, String?) async throws -> Value,
        apply: (Value) -> Void
    ) async {
        guard owns(request) else { return }
        defer { finish(request) }
        do {
            if refreshModem { try await scope.refreshModem() }
            guard owns(request) else { return }
            let value = try await scope.read(fetch)
            guard owns(request) else { return }
            apply(value)
            failure = nil
        } catch {
            guard owns(request), scope.available, !Task.isCancelled else { return }
            failure = .wrapping(error)
        }
    }

    func finish(_ request: Int) {
        guard owns(request) else { return }
        phase = .idle
    }

    func invalidate() {
        revision += 1
        phase = .idle
        failure = nil
    }
}
