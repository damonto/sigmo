import CryptoKit
import Observation
import UIKit

@MainActor @Observable
final class PushSubscription {
    private(set) var failures: [UUID: BackendFailure] = [:]
    private(set) var registered: Set<String> = []
    private(set) var identity: PushIdentity?
    @ObservationIgnored private let persistence: PushPersistence
    @ObservationIgnored private var registrationStamps: [String: String] = [:]

    init(identity: PushIdentity?, persistence: PushPersistence) {
        self.identity = identity
        self.persistence = persistence
    }

    func invalidate() { registered.removeAll() }

    func restoreIdentity(in state: NativePushState) {
        guard identity == nil else { return }
        do {
            if let data = try persistence.read("installation", false) {
                identity = try JSONDecoder().decode(PushIdentity.self, from: data)
            } else {
                let value = PushIdentity(id: UUID().uuidString, managementToken: PushIdentity.credential())
                try persist(value)
            }
            state.failure = nil
        } catch {
            _ = state.recordFailure(error)
            state.failure = .local("push.keychainUnavailable")
        }
    }

    func binding(sessionID: UUID) -> PushBinding? {
        guard let identity, let connection = identity.connections.first(where: { $0.configurationID == sessionID }) else { return nil }
        return identity.bindings.first { $0.backendID == connection.backendID }
    }

    func backendID(sessionID: UUID) -> String? {
        identity?.connections.first { $0.configurationID == sessionID }?.backendID
    }

    func setPreferences(sessionID: UUID, enabled: Bool? = nil, sms: Bool? = nil, reminders: Bool? = nil, calls: Bool? = nil, in state: NativePushState) {
        guard var next = identity, let binding = binding(sessionID: sessionID),
              let index = next.bindings.firstIndex(where: { $0.id == binding.id }) else { return }
        if let enabled { next.bindings[index].enabled = enabled }
        if let sms { next.bindings[index].sms = sms }
        if let reminders { next.bindings[index].reminders = reminders }
        if let calls { next.bindings[index].calls = calls }
        do {
            try persist(next)
            if !state.disabled, !next.bindings[index].enabled || !next.bindings[index].sms {
                try? PushArtworkCache.appGroup?.remove(backend: binding.backendID)
            }
            registered.remove(binding.id)
            state.configurationChanged()
            state.applyBadge()
        } catch {
            _ = state.recordFailure(error)
            state.failure = .local("push.keychainUnavailable")
        }
    }

    func reconcile(_ session: BackendSession, backends: inout Set<String>, in state: NativePushState) async {
        if let deadline = failures[session.id]?.retryAt, deadline > state.now(), failures[session.id]?.source == .backend { return }
        do {
            let overview = try await session.protectedRequest { api, token in try await api.nativePush(token: token) }
            guard !Task.isCancelled, state.store?.sessions[session.id] === session else { return }
            guard var next = identity else { return }
            let connection = PushConnection(configurationID: session.id, backendID: overview.backendId, address: session.configuration.address)
            next.connections.removeAll { $0.configurationID == session.id }
            next.connections.append(connection)
            var binding = next.bindings.first { $0.backendID == overview.backendId }
            if binding == nil && ((state.allowed && state.registration.hasRegisteredToken) || state.voipReady) {
                let value = PushBinding(id: UUID().uuidString, backendID: overview.backendId, sendToken: PushIdentity.credential())
                let record = PushDecryptionKey(backendID: overview.backendId, key: SymmetricKey(size: .bits256).withUnsafeBytes { Data($0) })
                try persistence.write("key-" + value.id, JSONEncoder().encode(record), true)
                next.bindings.append(value)
                binding = value
            }
            try persist(next)
            // A reset backend at the same URL is a different data owner.
            try removeInvalidConnections(state.store, in: state)
            state.badges.merge(MessageBadge(backendId: overview.backendId, revision: overview.revision, unreadCount: overview.unreadCount))
            guard backends.insert(overview.backendId).inserted else { failures[session.id] = nil; return }
            guard var binding, let identity else { failures[session.id] = nil; return }
            binding.calls = binding.allowsCalls && state.voipReady
            binding.enabled = binding.enabled && (state.allowed || binding.allowsCalls)
            binding.sms = binding.sms && state.allowed
            binding.reminders = binding.reminders && state.allowed
            guard !binding.enabled || state.voipReady || state.registration.apnsReady else { return }
            let stamp = "\(binding.enabled)|\(binding.sms)|\(binding.reminders)|\(binding.allowsCalls)|\(session.id)|\(session.accessRevision)|\(session.configuration.name)"
            let remote = overview.subscriptions.first { $0.id == binding.id }
            if registrationStamps[binding.id] != stamp || remote == nil || remote?.enabled != binding.enabled || remote?.sms != binding.sms || remote?.reminders != binding.reminders || (remote?.calls ?? false) != binding.allowsCalls {
                guard state.canContactGateway else { return }
                _ = try await state.gateway.register(binding: binding, identity: identity, backendID: session.id)
                try Task.checkCancellation()
                guard let keyData = try persistence.read("key-" + binding.id, true) else { throw PushPayloadError.missingKey }
                let key = try JSONDecoder().decode(PushDecryptionKey.self, from: keyData)
                let registration = NativePushRegistration(id: binding.id, installationId: identity.id, label: UIDevice.current.name,
                    backendName: session.configuration.name, sendToken: binding.sendToken, encryptionKey: key.key.base64EncodedString(),
                    sms: binding.sms, reminders: binding.reminders, enabled: binding.enabled, calls: binding.allowsCalls)
                try await session.protectedRequest { api, token in try await api.registerPush(registration, token: token) }
                registrationStamps[binding.id] = stamp
            }
            registered.insert(binding.id)
            failures[session.id] = nil
        } catch {
            if !Task.isCancelled { failures[session.id] = state.recordFailure(error) }
        }
    }

    func removeInvalidConnections(_ store: BackendStore?, in state: NativePushState) throws {
        guard let store, var next = identity else { return }
        next.connections.removeAll { connection in
            store.sessions[connection.configurationID]?.configuration.address != connection.address
        }
        // Retain address-to-backend identity for notification navigation through login.
        // Only the delivery grant is revoked when credentials expire or are removed.
        let removed = next.bindings.filter { binding in
            !next.connections.contains { connection in
                guard connection.backendID == binding.backendID, let session = store.sessions[connection.configurationID] else { return false }
                return session.authentication != .required
            }
        }
        next.bindings.removeAll { binding in removed.contains { $0.id == binding.id } }
        for binding in removed where !next.revocations.contains(binding.id) { next.revocations.append(binding.id) }
        for binding in removed where !(next.retiredKeys ?? []).contains(binding.id) {
            next.retiredKeys = (next.retiredKeys ?? []) + [binding.id]
        }
        try persist(next)
        for binding in removed {
            if !state.disabled { try? PushArtworkCache.appGroup?.remove(backend: binding.backendID) }
            state.badges.remove(binding.backendID)
            registered.remove(binding.id)
            registrationStamps[binding.id] = nil
        }
        if !removed.isEmpty { state.applyBadge() }
        try retireKeys()
    }

    private func retireKeys() throws {
        guard var next = identity else { return }
        for id in next.retiredKeys ?? [] {
            guard let data = try persistence.read("key-" + id, true) else {
                next.retiredKeys?.removeAll { $0 == id }
                continue
            }
            var record = try JSONDecoder().decode(PushDecryptionKey.self, from: data)
            if next.connections.contains(where: { $0.backendID == record.backendID }) {
                if record.allowsPreview != false {
                    record.allowsPreview = false
                    try persistence.write("key-" + id, JSONEncoder().encode(record), true)
                }
            } else {
                try persistence.write("key-" + id, nil, true)
                next.retiredKeys?.removeAll { $0 == id }
            }
        }
        try persist(next)
    }

    func revokePending(in state: NativePushState) async throws {
        guard state.canContactGateway, let identity else { return }
        for id in identity.revocations {
            do { try await state.gateway.revoke(id, identity: identity) }
            catch let error as BackendFailure where error.source == .pushGateway && error.status == 410 && error.code == "push_token_unregistered" { /* Confirmed removed. */ }
            try Task.checkCancellation()
            guard var next = self.identity else { return }
            next.revocations.removeAll { $0 == id }
            try persist(next)
        }
    }

    private func persist(_ value: PushIdentity) throws {
        guard identity != value else { return }
        try persistence.write("installation", JSONEncoder().encode(value), false)
        identity = value
    }
}
