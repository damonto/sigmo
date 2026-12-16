import Foundation

@MainActor
final class BackendRequestScope {
    private var cancellations: [UUID: () -> Void] = [:]
    private var revision = 0

    func cancel() {
        revision += 1
        for cancel in cancellations.values { cancel() }
        cancellations.removeAll()
    }

    func run<Value: Sendable>(
        in session: BackendSession,
        _ operation: @escaping @Sendable (BackendAPI, String?) async throws -> Value
    ) async throws -> Value {
        try Task.checkCancellation()
        guard session.canAccessDevices else { throw BackendFailure.local("status.loginRequired") }
        let current = revision
        let token = try await session.freshToken()
        try Task.checkCancellation()
        guard current == revision, session.canAccessDevices else { throw CancellationError() }
        let id = UUID()
        let task = Task {
            try Task.checkCancellation()
            return try await operation(session.api, token)
        }
        cancellations[id] = { task.cancel() }
        defer { cancellations[id] = nil }
        let result = await withTaskCancellationHandler {
            await task.result
        } onCancel: {
            task.cancel()
        }
        // A late authentication error must not revoke a replacement session.
        try Task.checkCancellation()
        guard current == revision, session.canAccessDevices else { throw CancellationError() }
        switch result {
        case .success(let value):
            return value
        case .failure(let error):
            if session.handleAuthenticationFailure(error), error is AccessChallenge {
                throw BackendFailure.local("status.loginRequired")
            }
            throw error
        }
    }
}
