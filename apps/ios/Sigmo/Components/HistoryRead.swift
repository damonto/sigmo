import Foundation
import Observation

// A newer query, push event or write supersedes a read. Overlapping callers
// for the same snapshot share the work, but each has its own cancellation.
@MainActor @Observable
final class HistoryRead<Query: Equatable, Value: Sendable> {
    private struct Key: Equatable {
        let query: Query
        let access: Int
        let event: Int?
    }

    private var pending: (key: Key, task: Task<Value, Error>)?
    @ObservationIgnored private var waiters: Set<UUID> = []
    var loading: Bool { pending != nil }

    func invalidate() {
        pending?.task.cancel()
        pending = nil
        waiters.removeAll()
    }

    private func cancelWaiter(_ id: UUID) {
        // A cancellation handler can arrive after a replacement read has started.
        guard waiters.remove(id) != nil, waiters.isEmpty else { return }
        invalidate()
    }

    func load(_ query: Query, in session: BackendSession, event: Int?,
              fetch: @escaping @MainActor () async throws -> Value,
              publish: (Result<Value, Error>) -> Void) async {
        guard !Task.isCancelled, session.canAccessDevices else { return }
        let key = Key(query: query, access: session.accessRevision, event: event)
        let task: Task<Value, Error>
        if let pending, pending.key == key {
            task = pending.task
        } else {
            invalidate()
            task = Task { try await fetch() }
            pending = (key, task)
        }
        let id = UUID()
        waiters.insert(id)
        let result = await withTaskCancellationHandler {
            await task.result
        } onCancel: {
            Task { @MainActor in self.cancelWaiter(id) }
        }
        guard !Task.isCancelled else { cancelWaiter(id); return }
        // The first live caller publishes once for all readers of this snapshot.
        guard pending?.task == task else { return }
        pending = nil
        waiters.removeAll()
        guard session.accessRevision == key.access, session.canAccessDevices else { return }
        publish(result)
    }
}
