import Foundation
import Observation

@MainActor @Observable
final class CommunicationState {
    let session: BackendSession
    let section: CommunicationSection
    var search = "" {
        didSet { if search != oldValue { resetHistory() } }
    }
    var unreadOnly = false
    var missedOnly = false {
        didSet { if missedOnly != oldValue { resetHistory() } }
    }
    private(set) var lines: [CommunicationLine] = []
    private var hasLoadedMore = false
    private(set) var failure: BackendFailure?
    private(set) var loading = false
    private(set) var threads: [CommunicationThread] = []
    private(set) var calls: [CallRecord] = []
    private(set) var cursor = ""
    @ObservationIgnored private var generation = 0

    init(session: BackendSession, section: CommunicationSection) {
        self.session = session
        self.section = section
    }

    var contacts: [SigmoContact] {
        guard !search.isEmpty else { return session.savedContacts }
        return session.savedContacts.filter { contact in
            contact.name.localizedStandardContains(search) || contact.numbers.contains { phone in
                phone.number.localizedStandardContains(search) || phone.key.localizedStandardContains(search)
            }
        }
    }

    var filteredThreads: [CommunicationThread] {
        unreadOnly ? threads.filter { $0.unreadCount > 0 || $0.markedUnread } : threads
    }

    var filteredCalls: [CallRecord] {
        missedOnly ? calls.filter(\.missed) : calls
    }

    var isEmpty: Bool {
        switch section {
        case .contacts: contacts.isEmpty
        case .messages: filteredThreads.isEmpty
        case .calls: filteredCalls.isEmpty
        }
    }

    private func resetHistory() {
        // Invalidate ownership immediately, including the debounce before the next request.
        generation += 1
        threads = []
        calls = []
        cursor = ""
        hasLoadedMore = false
        loading = false
        failure = nil
    }

    // Return only the failure from the load that still owns the current results.
    @discardableResult
    func load(more: Bool = false, force: Bool = false, automatic: Bool = false) async -> BackendFailure? {
        guard session.canAccessDevices, !Task.isCancelled else { return nil }
        guard !more || (!loading && !cursor.isEmpty) else { return nil }
        guard !automatic || (session.foreground && !loading && !hasLoadedMore) else { return nil }
        generation += 1
        let current = generation
        let access = session.accessRevision
        let search = search
        let cursor = more ? cursor : ""
        let missed = missedOnly
        loading = true
        defer { if current == generation { loading = false } }
        do {
            async let metadata = loadMetadata(force: force)
            switch section {
            case .contacts:
                try await session.refreshContacts(force: force)
            case .messages:
                let page = try await session.protectedRequest { api, token in try await api.messageThreads(search: search, cursor: cursor, token: token) }
                guard ownsLoad(current, accessRevision: access) else { return nil }
                threads = more ? threads + page.items : page.items
                self.cursor = page.nextCursor
                hasLoadedMore = more
            case .calls:
                let page = try await session.protectedRequest { api, token in try await api.callHistory(search: search, cursor: cursor, missed: missed, token: token) }
                guard ownsLoad(current, accessRevision: access) else { return nil }
                calls = more ? calls + page.items : page.items
                self.cursor = page.nextCursor
                hasLoadedMore = more
            }
            guard ownsLoad(current, accessRevision: access) else { return nil }
            loading = false
            failure = nil
            let inventory = await metadata
            if ownsLoad(current, accessRevision: access), let inventory { lines = inventory }
            return nil
        } catch {
            guard ownsLoad(current, accessRevision: access) else { return nil }
            let failure = BackendFailure.wrapping(error)
            self.failure = failure
            return failure
        }
    }

    private func ownsLoad(_ request: Int, accessRevision: Int) -> Bool {
        request == generation && accessRevision == session.accessRevision && !Task.isCancelled
    }

    private func loadMetadata(force: Bool) async -> [CommunicationLine]? {
        guard section != .contacts else { return nil }
        // Optional names and line labels must not delay or hide usable history.
        async let contacts: Void? = try? session.refreshContacts(force: force)
        if force { session.invalidateCommunicationLines() }
        let inventory = try? await session.communicationLines()
        _ = await contacts
        return inventory
    }

    @discardableResult
    func delete(_ id: String) async -> BackendFailure? {
        do {
            let section = section
            try await session.protectedRequest { api, token in
                switch section {
                case .contacts: try await api.deleteContact(id, token: token)
                case .messages: try await api.deleteThread(id, token: token)
                case .calls: try await api.deleteCallHistory(id, token: token)
                }
            }
        } catch {
            return Task.isCancelled ? nil : .wrapping(error)
        }
        threads.removeAll { $0.id == id }
        calls.removeAll { $0.id == id }
        await load(force: true)
        if section == .messages { await session.refreshUnreadCounts() }
        return nil
    }
}
