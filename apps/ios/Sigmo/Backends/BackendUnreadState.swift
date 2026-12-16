import Foundation
import Observation

@MainActor @Observable
final class BackendUnreadState {
    private(set) var communicationBackendID = ""
    private(set) var unreadCounts: [String: Int] = [:]
    private(set) var unreadMessageCount = 0
    @ObservationIgnored private var unreadRevision: Int64 = -1
    @ObservationIgnored private var unreadRequest = 0

    func clear() {
        unreadCounts = [:]
        unreadMessageCount = 0
        unreadRevision = -1
        unreadRequest += 1
    }

    func remove(_ id: String) { unreadCounts[id] = nil }

    func retain(_ modems: [Modem]) {
        unreadCounts = unreadCounts.filter { id, _ in modems.contains { $0.id == id } }
    }

    // Only an unfiltered snapshot can replace all module counts. The response's
    // top-level unreadCount belongs to the entire Sigmo, including unassigned history.
    func refresh(in session: BackendSession, after badge: MessageBadge?) async {
        guard session.canAccessDevices, session.hasLoadedModems else { return }
        if let badge, communicationBackendID.isEmpty { communicationBackendID = badge.backendId }
        if let badge, badge.backendId == communicationBackendID, badge.revision >= unreadRevision {
            // A successful read confirms the total even if refreshing device counts fails.
            unreadMessageCount = max(0, badge.unreadCount)
            unreadRevision = badge.revision
        }
        // An accepted read survives cancellation of its caller; only the refresh is optional.
        guard !Task.isCancelled else { return }
        unreadRequest += 1
        let request = unreadRequest
        let current = session.generation
        do {
            let snapshot = try await session.protectedRequest { api, token in
                try await api.conversations(modemID: nil, token: token)
            }
            guard session.isCurrent(current), request == unreadRequest else { return }
            if communicationBackendID != snapshot.backendId {
                communicationBackendID = snapshot.backendId
                session.clearCommunicationCache()
                unreadRevision = -1
            }
            guard snapshot.revision >= unreadRevision else { return }
            let ids = Set(session.modems.map(\.id))
            var counts: [String: Int] = [:]
            for conversation in snapshot.items where ids.contains(conversation.modemId) {
                counts[conversation.modemId, default: 0] += max(0, conversation.unreadCount)
            }
            unreadCounts = counts
            unreadMessageCount = max(0, snapshot.unreadCount)
            unreadRevision = snapshot.revision
        } catch {
            // Retain confirmed counts when the badge request fails. Authentication
            // revocation clears device data through session.protectedRequest.
            // An unavailable badge must not hide successfully loaded devices.
        }
    }
}
