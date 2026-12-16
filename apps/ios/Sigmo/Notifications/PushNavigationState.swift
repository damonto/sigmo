import Foundation
import Observation

@MainActor @Observable
final class PushNavigationState {
    private(set) var eventRevision = 0
    var navigationFailure: BackendFailure? {
        didSet {
            if let navigationFailure, navigationFailure != oldValue {
                AppDiagnostics.record(navigationFailure, category: "push", operation: "notification.navigation.failed")
            }
        }
    }
    var pendingNavigation: PushNavigation?
    var visibleConversation: PushConversation?
    var visibleThread: PushThread?

    func receive(_ content: PushContent?, tapped: Bool, identity: PushIdentity?) -> Bool {
        AppDiagnostics.record("notification.received", category: "push", fields: ["decoded": String(content != nil), "tapped": String(tapped)])
        eventRevision += 1
        guard let content else {
            if tapped { navigationFailure = .local("push.unavailableNotification") }
            return false
        }
        if identity == nil {
            if tapped { pendingNavigation = PushNavigation(content: content) }
            return false
        }
        guard identity?.connections.contains(where: { $0.backendID == content.backendId }) == true else {
            if tapped { navigationFailure = .local("push.connectionRemoved") }
            return false
        }
        if tapped { pendingNavigation = PushNavigation(content: content) }
        guard content.kind == "sms" else { return false }
        if visibleConversation == PushConversation(backendID: content.backendId, conversationID: content.conversationId ?? "") { return true }
        guard let thread = visibleThread, thread.backendID == content.backendId else { return false }
        if let id = content.conversationId, thread.conversationIDs.contains(id) { return true }
        // A new SIM can create another source conversation for the visible correspondent.
        guard let sender = content.sender, !sender.isEmpty else { return false }
        if sender.trimmingCharacters(in: .whitespacesAndNewlines) == thread.participant { return true }
        return PhoneNumberKey.smsSender(sender) == thread.participant
    }

    func connection(for content: PushContent, in store: BackendStore, identity: PushIdentity?) -> BackendConfiguration? {
        let connections = identity?.connections.filter { $0.backendID == content.backendId } ?? []
        let candidates = store.settings.backends.filter { configuration in
            connections.contains { $0.configurationID == configuration.id && $0.address == configuration.address }
        }
        return candidates.first { store.sessions[$0.id]?.canAccessDevices == true } ?? candidates.first
    }

    func takeNavigation(in store: BackendStore, active: Bool, identity: PushIdentity?) -> BackendDestination? {
        // A notification response can arrive before the scene is foregrounded.
        // Retain the target until the navigation stack can present its destination.
        guard active, identity != nil, let navigation = pendingNavigation, store.configurationLoaded else { return nil }
        guard let connection = connection(for: navigation.content, in: store, identity: identity) else {
            navigationFailure = .local("push.connectionRemoved")
            pendingNavigation = nil
            return nil
        }
        let content = navigation.content
        pendingNavigation = nil
        if content.kind == "sms", let conversationID = content.conversationId {
            return .messages(connection.id, content.modemId ?? "", conversationID)
        }
        if content.kind == "reminder", let profileID = content.profileId {
            return .reminder(connection.id, content.modemId ?? "", profileID, content.profileType ?? "", content.seId ?? "")
        }
        navigationFailure = .local("push.unavailableNotification")
        return nil
    }
}
