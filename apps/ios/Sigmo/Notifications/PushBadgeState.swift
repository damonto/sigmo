import Foundation

@MainActor
final class PushBadgeState {
    private var badges: [String: MessageBadge] = [:]
    private var badgeTask: Task<Void, Never>?
    private var pendingCount: Int?

    func remove(_ id: String) { badges[id] = nil }

    func merge(_ result: GatewayRegistration) {
        for badge in result.backends ?? [] { merge(badge) }
    }

    func merge(_ badge: MessageBadge) {
        if badge.revision >= (badges[badge.backendId]?.revision ?? -1) { badges[badge.backendId] = badge }
    }

    func count(for bindings: [PushBinding]) -> Int {
        bindings.filter { $0.enabled && $0.sms }.reduce(0) { $0 + (badges[$1.backendID]?.unreadCount ?? 0) }
    }

    func apply(in state: NativePushState) {
        guard !state.disabled else { return }
        pendingCount = state.allowed ? count(for: state.identity?.bindings ?? []) : 0
        // Cancelling a task cannot retract a badge write already sent to iOS.
        // Finish it before applying the most recent count.
        guard badgeTask == nil else { return }
        badgeTask = Task { [weak state] in
            defer { badgeTask = nil }
            while let count = pendingCount, let state {
                pendingCount = nil
                do { try await state.notificationAccess.setBadge(count) }
                catch { if pendingCount == nil { state.failure = state.recordFailure(error) } }
            }
        }
    }
}
