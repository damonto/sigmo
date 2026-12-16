import Foundation
import Observation

@MainActor @Observable
final class CommunicationThreadState {
    let session: BackendSession
    let threadID: String
    private(set) var messages: [CommunicationMessage] = []
    private(set) var cursor = ""
    private(set) var loaded = false
    private(set) var loading = false
    var failure: BackendFailure?
    @ObservationIgnored private var acknowledged: Set<Int64> = []
    @ObservationIgnored private var acknowledgmentTask: Task<MessageBadge?, Never>?
    @ObservationIgnored private var revision = 0
    @ObservationIgnored private var headCursor: String?

    init(session: BackendSession, threadID: String) {
        self.session = session
        self.threadID = threadID
    }

    func poll() async {
        guard session.foreground else { return }
        await load(preserve: true)
    }

    func load(more: Bool = false, preserve: Bool = false, force: Bool = false) async {
        guard force || !loading, !Task.isCancelled, session.canAccessDevices,
              !more || (loaded && !cursor.isEmpty) else { return }
        revision += 1
        let current = revision
        loading = true
        defer { if revision == current { loading = false } }
        let id = threadID
        do {
            let result = try await MessagePagination<CommunicationPage<CommunicationMessage>>.load(
                existing: messages, cursor: cursor, head: headCursor, more: more, preserve: preserve && loaded
            ) { next in
                guard current == revision else { throw CancellationError() }
                return try await session.protectedRequest { api, token in
                    try await api.threadMessages(id, cursor: next, token: token)
                }
            }
            guard current == revision, !Task.isCancelled else { return }
            messages = result.messages.sorted {
                ($0.$timestamp ?? .distantPast, $0.id) < ($1.$timestamp ?? .distantPast, $1.id)
            }
            // A read snapshot started before an acknowledgment cannot undo it.
            for index in messages.indices where acknowledged.contains(messages[index].id) { messages[index].read = true }
            cursor = result.cursor
            headCursor = result.head
            loaded = true
            failure = nil
        } catch {
            if current == revision, !Task.isCancelled { failure = .wrapping(error) }
        }
    }

    func acknowledge(_ message: CommunicationMessage) async -> MessageBadge? {
        await acknowledge([message.id])
    }

    func acknowledge(_ visibleIDs: Set<Int64>) async -> MessageBadge? {
        // Visibility changes may cancel the debounce caller, but not an accepted
        // read batch. Serialize successors so overlapping IDs are never skipped.
        while let pending = acknowledgmentTask {
            _ = await pending.value
            if Task.isCancelled { return nil }
        }
        guard !Task.isCancelled else { return nil }
        let task = Task { @MainActor in
            defer { acknowledgmentTask = nil }
            return await acknowledgeBatch(visibleIDs)
        }
        acknowledgmentTask = task
        let badge = await task.value
        if let badge { await session.refreshUnreadCounts(after: badge) }
        return badge
    }

    private func acknowledgeBatch(_ visibleIDs: Set<Int64>) async -> MessageBadge? {
        let ids = messages.filter {
            visibleIDs.contains($0.id) && $0.incoming && !$0.read &&
                !acknowledged.contains($0.id)
        }.prefix(1000).map(\.id)
        guard !ids.isEmpty, !Task.isCancelled else { return nil }
        let id = threadID
        do {
            let badge = try await session.protectedRequest { api, token in
                try await api.readThread(id, messageIDs: ids, token: token)
            }
            try Task.checkCancellation()
            acknowledged.formUnion(ids)
            for index in messages.indices where acknowledged.contains(messages[index].id) { messages[index].read = true }
            return badge
        } catch {
            if !Task.isCancelled, session.canAccessDevices { failure = .wrapping(error) }
            return nil
        }
    }
}
