import Foundation
import Observation

@MainActor @Observable
final class MessageThreadState {
    enum ReplyAvailability {
        case available, inactive, locked, unavailable
    }

    private typealias Pagination = MessagePagination<ConversationMessagePage>
    private let history = HistoryRead<String, Pagination>()
    let session: BackendSession
    private(set) var conversation: SMSConversation
    var draft = ""
    private var replacementProfileID: String?
    private(set) var messages: [SMSMessage] = []
    private(set) var cursor = ""
    private(set) var loaded = false
    var loading: Bool { history.loading }
    private(set) var sending = false
    private var loadFailure: BackendFailure?
    private(set) var sendFailure: BackendFailure?
    var failure: BackendFailure? { sendFailure ?? loadFailure }
    private(set) var badge: MessageBadge?
    private(set) var snapshotBadge: MessageBadge?
    private var latestBadgeRevision: Int64 { max(badge?.revision ?? -1, snapshotBadge?.revision ?? -1) }
    @ObservationIgnored private var revision = 0
    @ObservationIgnored private var acknowledged: Int64
    @ObservationIgnored private var manuallyUnread: Bool
    @ObservationIgnored private var headCursor: String?

    init(session: BackendSession, conversation: SMSConversation) {
        self.session = session
        self.conversation = conversation
        acknowledged = conversation.readThroughMessageId
        manuallyUnread = conversation.markedUnread
    }

    var modem: Modem? { session.modems.first { $0.id == conversation.modemId } }
    var sendingProfileID: String { replacementProfileID ?? conversation.profileId }
    var canUseActive: Bool { modem.map { !$0.sim.identifier.isEmpty && $0.state != "locked" && $0.sim.identifier != sendingProfileID } ?? false }
    func useActiveProfile() { replacementProfileID = modem?.sim.identifier }
    var replyAvailability: ReplyAvailability {
        guard session.canAccessDevices, !conversation.modemId.isEmpty, let modem else { return .unavailable }
        if modem.state == "locked" { return .locked }
        if modem.sim.identifier.isEmpty || modem.sim.identifier != sendingProfileID { return .inactive }
        return .available
    }
    var canSend: Bool { replyAvailability == .available }

    func load(more: Bool = false, event: Int? = nil) async {
        guard !sending, !more || (!loading && !cursor.isEmpty) else { return }
        let id = conversation.id
        await history.load(more ? cursor : "", in: session, event: event) {
            [session, messages, cursor, headCursor, loaded] in
            try await Pagination.load(existing: messages, cursor: cursor, head: headCursor, more: more, preserve: loaded) { next in
                let page = try await session.protectedRequest { api, token in
                    try await api.conversationMessagePage(id, cursor: next, token: token)
                }
                guard page.conversation.id == id else { throw BackendFailure.local("api.invalidResponse") }
                return page
            }
        } publish: { result in
            switch result {
            case .success(let page): apply(page)
            case .failure(let error): loadFailure = .wrapping(error)
            }
        }
    }

    private func apply(_ result: Pagination) {
        let page = result.lastPage
        messages = result.messages.sorted { ($0.timestamp, $0.id) < ($1.timestamp, $1.id) }
        cursor = result.cursor
        headCursor = result.head
        if page.revision >= latestBadgeRevision {
            conversation.readThroughMessageId = page.conversation.readThroughMessageId
            conversation.markedUnread = page.conversation.markedUnread
            conversation.unreadCount = page.conversation.unreadCount
            acknowledged = max(acknowledged, conversation.readThroughMessageId)
            manuallyUnread = conversation.markedUnread
            snapshotBadge = MessageBadge(backendId: page.backendId, revision: page.revision, unreadCount: page.unreadCount)
        }
        loaded = true
        loadFailure = nil
    }

    func markRead(through id: Int64) async {
        guard session.canAccessDevices, id > acknowledged || manuallyUnread else { return }
        let conversationID = conversation.id
        let current = revision
        do {
            let result = try await session.protectedRequest { api, token in
                try await api.updateConversation(conversationID, read: ConversationRead(readThroughMessageId: id, markedUnread: false), token: token)
            }
            guard !Task.isCancelled, current == revision else { return }
            guard result.revision >= latestBadgeRevision else { return }
            acknowledged = max(acknowledged, id)
            manuallyUnread = false
            badge = result
            await session.refreshUnreadCounts(after: result)
        } catch { /* A later visible-message acknowledgment retries a canceled/offline read. */ }
    }

    @discardableResult
    func send() async -> String? {
        guard canSend, !sending, !draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
        revision += 1
        let current = revision
        let submission = SMSSubmission(to: conversation.participant, text: draft, expectedProfileId: sendingProfileID)
        let modemID = conversation.modemId
        history.invalidate()
        sending = true
        sendFailure = nil
        do {
            let sent = try await session.protectedRequest { api, token in try await api.sendMessage(modemID: modemID, submission: submission, token: token) }
            guard current == revision else { return nil }
            draft = ""
            replacementProfileID = nil
            sending = false
            if let id = sent.conversationId, id != conversation.id { return id }
            await load()
        } catch {
            if current == revision {
                let error = BackendFailure.wrapping(error)
                sendFailure = error.unconfirmedMessageSend || Task.isCancelled ? .local("messages.resultUnknown") : error
                sending = false
                if !Task.isCancelled { await load() }
            }
        }
        return nil
    }

    func clear() {
        history.invalidate()
        revision += 1
        messages = []
        cursor = ""
        headCursor = nil
        draft = ""
        replacementProfileID = nil
        sending = false
        loaded = false
        loadFailure = nil
        sendFailure = nil
        badge = nil
        snapshotBadge = nil
    }
}
