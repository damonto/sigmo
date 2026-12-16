import Observation
import SwiftUI
import UserNotifications

struct PushLifecycle: Equatable {
    let revision: Int
    let connections: [String]
}

extension EnvironmentValues {
    @Entry var nativePush: NativePushState? = nil
}

// Permission prompts belong to ordinary notifications. A pending prompt must
// never suspend VoIP registration or backend subscription reconciliation.
@MainActor
struct PushNotificationAccess {
    let status: () async -> UNAuthorizationStatus
    let request: () async throws -> Void
    let register: () -> Void
    let setBadge: (Int) async throws -> Void

    static let system = PushNotificationAccess(
        status: { await UNUserNotificationCenter.current().notificationSettings().authorizationStatus },
        request: { _ = try await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .badge, .sound]) },
        register: { UIApplication.shared.registerForRemoteNotifications() },
        setBadge: { try await UNUserNotificationCenter.current().setBadgeCount($0) })
}

@MainActor @Observable
final class NativePushState {
    let registration: PushRegistration
    private let subscriptions: PushSubscription
    let badges = PushBadgeState()
    private let navigation = PushNavigationState()
    var identity: PushIdentity? { subscriptions.identity }
    var authorization: UNAuthorizationStatus { registration.authorization }
    var allowed: Bool { registration.allowed }
    var voipReady: Bool { registration.voipReady }
    var voipFailure: BackendFailure? { registration.voipFailure }
    var eventRevision: Int { navigation.eventRevision }
    var failures: [UUID: BackendFailure] { subscriptions.failures }
    var registered: Set<String> { subscriptions.registered }
    var navigationFailure: BackendFailure? {
        get { navigation.navigationFailure }
        set { navigation.navigationFailure = newValue }
    }
    var pendingNavigation: PushNavigation? {
        get { navigation.pendingNavigation }
        set { navigation.pendingNavigation = newValue }
    }
    var visibleConversation: PushConversation? {
        get { navigation.visibleConversation }
        set { navigation.visibleConversation = newValue }
    }
    var visibleThread: PushThread? {
        get { navigation.visibleThread }
        set { navigation.visibleThread = newValue }
    }
    private(set) var configurationRevision = 0
    var failure: BackendFailure?
    @ObservationIgnored let disabled: Bool
    @ObservationIgnored private let persistence: PushPersistence
    @ObservationIgnored let gateway: PushGateway
    @ObservationIgnored let notificationAccess: PushNotificationAccess
    @ObservationIgnored private let center = UNUserNotificationCenter.current()
    @ObservationIgnored private(set) weak var store: BackendStore?
    @ObservationIgnored private var previewSettings: PushPreviewSettings?
    @ObservationIgnored let now: () -> Date

    init(disabled: Bool = false, identity initialIdentity: PushIdentity? = nil, persistence: PushPersistence = .keychain,
         gateway: PushGateway = PushGateway(), notificationAccess: PushNotificationAccess = .system,
         now: @escaping () -> Date = Date.init) {
        self.disabled = disabled
        self.persistence = persistence
        self.subscriptions = PushSubscription(identity: initialIdentity, persistence: persistence)
        self.registration = PushRegistration(now: now)
        self.gateway = gateway
        self.notificationAccess = notificationAccess
        self.now = now
        guard !disabled else { return }
        restoreIdentity()
    }

    var hasIdentity: Bool { identity != nil }

    var canContactGateway: Bool { registration.canContactGateway }
    func recordFailure(_ error: Error) -> BackendFailure { registration.recordFailure(error) }
    func configurationChanged() { configurationRevision += 1 }
    func registrationChanged() {
        subscriptions.invalidate()
        configurationChanged()
    }

    func registeredVoIP(token: Data?) { registration.registeredVoIP(token: token, in: self) }
    func registered(token: Data) { registration.registered(token: token, in: self) }
    func restoreIdentity() { subscriptions.restoreIdentity(in: self) }
    func binding(sessionID: UUID) -> PushBinding? { subscriptions.binding(sessionID: sessionID) }
    func backendID(sessionID: UUID) -> String? { subscriptions.backendID(sessionID: sessionID) }
    func removeInvalidConnections(_ store: BackendStore?) throws { try subscriptions.removeInvalidConnections(store, in: self) }
    func applyBadge() { badges.apply(in: self) }

    func setPreferences(sessionID: UUID, enabled: Bool? = nil, sms: Bool? = nil, reminders: Bool? = nil, calls: Bool? = nil) {
        subscriptions.setPreferences(sessionID: sessionID, enabled: enabled, sms: sms, reminders: reminders, calls: calls, in: self)
    }

    func lifecycle(store: BackendStore) -> PushLifecycle {
        PushLifecycle(revision: configurationRevision, connections: store.settings.backends.map { configuration in
            let session = store.sessions[configuration.id]
            return "\(configuration.id)|\(configuration.address)|\(configuration.name)|\(session?.authentication.rawValue ?? "")|\(session?.license.rawValue ?? "")|\(session?.accessRevision ?? 0)|\(session?.hasLoadedModems ?? false)"
        })
    }

    func run(store: BackendStore) async {
        guard !disabled else { return }
        self.store = store
        async let artwork: Void = runArtworkSync(store: store)
        while store.foreground, !Task.isCancelled {
            await reconcile(store: store)
            do { try await Task.sleep(for: .seconds(30)) } catch { return }
        }
        await artwork
    }

    private func runArtworkSync(store: BackendStore) async {
        guard let cache = PushArtworkCache.appGroup else { return }
        let sync = PushArtworkSync(cache: cache)
        while store.foreground, !Task.isCancelled {
            var seen: Set<String> = []
            for configuration in store.settings.backends {
                guard !Task.isCancelled else { return }
                guard let session = store.sessions[configuration.id], let binding = artworkBinding(for: session),
                      seen.insert(binding.backendID).inserted else { continue }
                let revision = session.accessRevision
                await sync.synchronize(session, backend: binding.backendID) {
                    store.foreground && store.sessions[session.id] === session && session.accessRevision == revision &&
                        self.artworkBinding(for: session)?.id == binding.id
                }
            }
            do { try await Task.sleep(for: .seconds(30)) } catch { return }
        }
    }

    private func artworkBinding(for session: BackendSession) -> PushBinding? {
        guard session.canAccessDevices, let identity,
              let connection = identity.connections.first(where: { $0.configurationID == session.id && $0.address == session.configuration.address }),
              connection.backendID == session.communicationBackendID else { return nil }
        return identity.bindings.first { $0.backendID == connection.backendID && $0.enabled && $0.sms }
    }

    func retry() {
        if !disabled { restoreIdentity() }
        registration.retry()
        configurationRevision += 1
    }

    func record(_ badge: MessageBadge, sessionID: UUID) {
        guard backendID(sessionID: sessionID) == badge.backendId else { return }
        badges.merge(badge)
        applyBadge()
    }

    func receive(_ content: PushContent?, tapped: Bool) -> Bool {
        if content != nil, !disabled { restoreIdentity() }
        return navigation.receive(content, tapped: tapped, identity: identity)
    }

    nonisolated func receiveResponse(_ content: PushContent?, action: String, completion: @escaping @Sendable () -> Void) {
        // UIKit restores the foreground scene from this completion. The async
        // delegate bridge can invoke it on a worker thread and crash on a tap.
        Task { @MainActor in
            defer { completion() }
            guard action == UNNotificationDefaultActionIdentifier else { return }
            let state = UIApplication.shared.applicationState.rawValue
            AppDiagnostics.record("notification.defaultAction", category: "push", fields: ["decoded": String(content != nil), "applicationState": String(state)])
            let suppress = receive(content, tapped: true)
            AppDiagnostics.record("notification.processed", category: "push", fields: ["tapped": "true", "suppressed": String(suppress)])
        }
    }

    func connection(for content: PushContent, in store: BackendStore) -> BackendConfiguration? {
        navigation.connection(for: content, in: store, identity: identity)
    }

    func takeNavigation(in store: BackendStore, active: Bool) -> BackendDestination? {
        navigation.takeNavigation(in: store, active: active, identity: identity)
    }

    func removeNotifications(backendID: String, conversationID: String) async {
        let notifications = await center.deliveredNotifications()
        let identifiers = notifications.compactMap { notification -> String? in
            guard let data = Self.envelopeData(notification.request.content.userInfo),
                  let content = try? PushPayload.decode(data), content.backendId == backendID,
                  content.conversationId == conversationID else { return nil }
            return notification.request.identifier
        }
        center.removeDeliveredNotifications(withIdentifiers: identifiers)
    }

    nonisolated static func envelopeData(_ userInfo: [AnyHashable: Any]) -> Data? {
        guard let encrypted = userInfo["sigmo"] else { return nil }
        return try? JSONSerialization.data(withJSONObject: encrypted)
    }

    func reconcile(store: BackendStore) async {
        self.store = store
        guard store.configurationLoaded else { return }
        do {
            let settings = PushPreviewSettings(includesBackendName: store.settings.backends.count != 1)
            if previewSettings != settings {
                try persistence.write(PushPreviewSettings.keychainAccount, JSONEncoder().encode(settings), true)
                previewSettings = settings
            }
        } catch {
            // Preview formatting must not block revocation or push registration.
            AppDiagnostics.record(error, category: "push", operation: "preview.settings.write.failed")
        }
        restoreIdentity()
        guard identity != nil else { return }
        if canContactGateway { failure = nil }
        do {
            try removeInvalidConnections(store)
        } catch {
            _ = recordFailure(error)
            failure = .local("push.keychainUnavailable")
            return
        }
        do {
            try await subscriptions.revokePending(in: self)
        } catch {
            if !Task.isCancelled { failure = recordFailure(error) }
        }
        guard !Task.isCancelled else { return }
        await registration.reconcile(in: self, store: store)
        // A gateway outage must not prevent discovering backend identity or read state.
        var reconciledBackends: Set<String> = []
        for configuration in store.settings.backends {
            guard !Task.isCancelled else { return }
            guard let session = store.sessions[configuration.id], session.canAccessDevices else { continue }
            await subscriptions.reconcile(session, backends: &reconciledBackends, in: self)
        }
        guard !Task.isCancelled else { return }
        do {
            if canContactGateway, let identity, registration.hasRegisteredToken {
                let result = try await gateway.badge(identity: identity)
                try Task.checkCancellation()
                badges.merge(result)
            }
        } catch {
            if !Task.isCancelled { failure = recordFailure(error) }
        }
        if !Task.isCancelled { applyBadge() }
    }
}
