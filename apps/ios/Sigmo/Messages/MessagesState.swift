import Foundation
import Observation

@MainActor @Observable
final class MessagesState: Identifiable {
    private struct Query: Equatable, Sendable {
        let search: String
        let historical: Bool
    }

    private let history = HistoryRead<Query, MessageSnapshot>()
    let session: BackendSession
    let modemID: String
    private let expectedProfileID: String?
    var search = ""
    var unreadOnly = false
    var historical = false
    var newRecipient = ""
    var newDraft = ""
    private(set) var items: [SMSConversation] = []
    var loading: Bool { history.loading }
    private(set) var loaded = false
    private(set) var sending = false
    private var loadFailure: BackendFailure?
    private(set) var sendFailure: BackendFailure?
    var failure: BackendFailure? { sendFailure ?? loadFailure }
    private(set) var badge: MessageBadge?
    // Polls may overlap an action; only clearing the page invalidates its result.
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var threads: [String: MessageThreadState] = [:]

    init(session: BackendSession, modemID: String, expectedProfileID: String? = nil) {
        self.session = session
        self.modemID = modemID
        self.expectedProfileID = expectedProfileID
    }

    var modem: Modem? { session.modems.first { $0.id == modemID } }
    var searchQuery: String { search.trimmingCharacters(in: .whitespacesAndNewlines) }
    var visibleItems: [SMSConversation] { unreadOnly ? items.filter { $0.unreadCount > 0 } : items }
    var unreadCount: Int { items.reduce(0) { $0 + $1.unreadCount } }

    func load(event: Int? = nil) async {
        guard !sending else { return }
        let query = Query(search: searchQuery, historical: historical)
        await history.load(query, in: session, event: event) { [session, modemID] in
            try await session.protectedRequest { api, token in
                try await api.conversations(modemID: query.historical ? nil : modemID, search: query.search,
                                            unassigned: query.historical, token: token)
            }
        } publish: { result in
            // Input can change during the debounce before the next load starts.
            guard query.search == searchQuery, query.historical == historical else { return }
            switch result {
            case .success(let snapshot):
                items = snapshot.items
                badge = MessageBadge(backendId: snapshot.backendId, revision: snapshot.revision, unreadCount: snapshot.unreadCount)
                loaded = true
                loadFailure = nil
            case .failure(let error):
                loadFailure = .wrapping(error)
            }
        }
    }

    func thread(_ conversation: SMSConversation) -> MessageThreadState {
        if let thread = threads[conversation.id] { return thread }
        let thread = MessageThreadState(session: session, conversation: conversation)
        threads[conversation.id] = thread
        return thread
    }

    func sendReply(from source: MessageThreadState) async -> SMSConversation? {
        let current = generation
        guard threads[source.conversation.id] === source,
              let id = await source.send(), current == generation, !Task.isCancelled else { return nil }
        // Delivery is already confirmed. A failed lookup must never restore the draft.
        let target = await find(id)
        guard current == generation, threads[source.conversation.id] === source, !Task.isCancelled else { return nil }
        return target
    }

    func find(_ id: String) async -> SMSConversation? {
        if let item = items.first(where: { $0.id == id }) { return item }
        let current = generation
        do {
            let snapshot = try await session.protectedRequest { api, token in try await api.conversations(modemID: nil, token: token) }
            guard current == generation, !Task.isCancelled else { return nil }
            return snapshot.items.first { $0.id == id }
        } catch {
            if current == generation, !Task.isCancelled { loadFailure = .wrapping(error) }
            return nil
        }
    }

    func mark(_ conversation: SMSConversation, unread: Bool) async {
        guard !Task.isCancelled else { return }
        let current = generation
        let read = unread ? ConversationRead(markedUnread: true) : ConversationRead(readThroughMessageId: conversation.lastMessageId ?? conversation.latestMessage.id, markedUnread: false)
        do {
            let badge = try await session.protectedRequest { api, token in try await api.updateConversation(conversation.id, read: read, token: token) }
            guard current == generation, !Task.isCancelled else { return }
            self.badge = badge
            await session.refreshUnreadCounts(after: badge)
            guard current == generation, !Task.isCancelled else { return }
            history.invalidate()
            await load()
        } catch { if current == generation, !Task.isCancelled { loadFailure = .wrapping(error) } }
    }

    func delete(_ conversation: SMSConversation) async -> Bool {
        guard !Task.isCancelled else { return false }
        let current = generation
        do {
            try await session.protectedRequest { api, token in
                try await api.deleteConversation(conversation.id, token: token)
            }
            guard current == generation, !Task.isCancelled else { return false }
            threads[conversation.id]?.clear()
            threads[conversation.id] = nil
            await session.refreshUnreadCounts()
            guard current == generation, !Task.isCancelled else { return false }
            history.invalidate()
            await load()
            return current == generation && !Task.isCancelled
        } catch {
            if current == generation, !Task.isCancelled { loadFailure = .wrapping(error) }
            return false
        }
    }

    func sendNew() async -> SMSConversation? {
        guard !sending, !Task.isCancelled, let modem, !modem.sim.identifier.isEmpty else { return nil }
        if let expectedProfileID, expectedProfileID != modem.sim.identifier {
            sendFailure = .local("messages.inactiveLine")
            return nil
        }
        let submission = SMSSubmission(to: PhoneNumberDisplay.submission(newRecipient, regionCode: modem.sim.regionCode), text: newDraft, expectedProfileId: modem.sim.identifier)
        guard !submission.to.isEmpty, !submission.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        let modemID = modemID
        let current = generation
        history.invalidate()
        sending = true
        sendFailure = nil
        do {
            let result = try await session.protectedRequest { api, token in try await api.sendMessage(modemID: modemID, submission: submission, token: token) }
            guard current == generation else { return nil }
            newRecipient = ""
            newDraft = ""
            sending = false
            await load()
            guard current == generation, !Task.isCancelled else { return nil }
            return items.first { $0.id == result.conversationId || ($0.profileId == submission.expectedProfileId && $0.participant == result.to) }
        } catch {
            guard current == generation else { return nil }
            let error = BackendFailure.wrapping(error)
            sendFailure = error.unconfirmedMessageSend || Task.isCancelled ? .local("messages.resultUnknown") : error
            sending = false
            if !Task.isCancelled { await load() }
            return nil
        }
    }

    func clear() {
        history.invalidate()
        generation += 1
        for thread in threads.values { thread.clear() }
        threads = [:]
        items = []
        search = ""
        newDraft = ""
        newRecipient = ""
        badge = nil
        loaded = false
        loadFailure = nil
        sendFailure = nil
        sending = false
    }
}
