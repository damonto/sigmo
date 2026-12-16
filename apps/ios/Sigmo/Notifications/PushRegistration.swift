import Observation
import UIKit
import UserNotifications

@MainActor @Observable
final class PushRegistration {
    private(set) var authorization: UNAuthorizationStatus = .notDetermined {
        didSet {
            if authorization != oldValue {
                AppDiagnostics.record("authorization.changed", category: "push", fields: ["state": String(authorization.rawValue)])
            }
        }
    }
    private(set) var voipFailure: BackendFailure?
    @ObservationIgnored private var deviceToken: String?
    @ObservationIgnored private var registeredToken: String?
    private var registeredVoIPToken: String?
    @ObservationIgnored private var voipToken: String?
    @ObservationIgnored private var voipRevision = 0
    @ObservationIgnored private var voipRegistration: Task<Void, Never>?
    @ObservationIgnored private var authorizationTask: Task<Void, Never>?
    @ObservationIgnored private var authorizationRequested = false
    private let now: () -> Date
    init(now: @escaping () -> Date) { self.now = now }

    @ObservationIgnored private var gatewayRetryAt: Date?

    var voipReady: Bool { registeredVoIPToken?.isEmpty == false }
    var allowed: Bool { [.authorized, .provisional, .ephemeral].contains(authorization) }

    func registeredVoIP(token: Data?, in state: NativePushState) {
        guard !state.disabled else { return }
        AppDiagnostics.record(token == nil ? "voip.token.invalidated" : "voip.token.registered", category: "push")
        let value = token?.map { String(format: "%02x", $0) }.joined() ?? ""
        guard voipToken != value else { return }
        voipToken = value
        voipRevision += 1
        registeredVoIPToken = nil
        voipFailure = nil
        registerVoIP(in: state)
    }

    // Serialize writes to the installation. If PushKit replaces a token during
    // a request, skip intermediate tokens and only publish the latest result.
    private func registerVoIP(in state: NativePushState) {
        guard voipRegistration == nil, voipToken != nil, registeredVoIPToken == nil, canContactGateway else { return }
        voipRegistration = Task {
            defer { voipRegistration = nil }
            state.restoreIdentity()
            guard let identity = state.identity else { return }
            while let token = voipToken, canContactGateway {
                let revision = voipRevision
                do {
                    _ = try await state.gateway.register(identity: identity, voipToken: token,
                                                         environment: environment, label: UIDevice.current.name)
                    guard revision == voipRevision else { continue }
                    registeredVoIPToken = token
                    voipFailure = nil
                    AppDiagnostics.record("voip.registration.completed", category: "push")
                    state.registrationChanged()
                } catch {
                    guard revision == voipRevision else { continue }
                    voipFailure = recordFailure(error)
                }
                return
            }
        }
    }

    func registered(token: Data, in state: NativePushState) {
        let value = token.map { String(format: "%02x", $0) }.joined()
        guard deviceToken != value else { return }
        AppDiagnostics.record("notification.token.registered", category: "push")
        deviceToken = value
        state.registrationChanged()
    }

    func retry() { authorizationRequested = false }

    var apnsReady: Bool { deviceToken != nil && registeredToken == deviceToken }
    var hasRegisteredToken: Bool { registeredToken != nil }

    func reconcile(in state: NativePushState, store: BackendStore) async {
        registerVoIP(in: state)
        await voipRegistration?.value
        guard !Task.isCancelled else { return }
        let status = await state.notificationAccess.status()
        guard !Task.isCancelled else { return }
        authorization = status
        if authorization == .notDetermined, !authorizationRequested, authorizationTask == nil,
           store.sessions.values.contains(where: { $0.canAccessDevices && $0.hasLoadedModems }) {
            requestNotificationAccess(in: state)
        }
        guard allowed else { return }
        // Ask APNs every foreground launch. The token is deliberately not persisted.
        state.notificationAccess.register()
        guard canContactGateway, let identity = state.identity, let deviceToken, registeredToken != deviceToken else { return }
        do {
            let result = try await state.gateway.register(identity: identity, deviceToken: deviceToken, environment: environment, label: UIDevice.current.name)
            guard !Task.isCancelled, self.deviceToken == deviceToken else { return }
            registeredToken = deviceToken
            state.badges.merge(result)
        } catch {
            guard !Task.isCancelled, self.deviceToken == deviceToken else { return }
            state.failure = recordFailure(error)
        }
    }

    private func requestNotificationAccess(in state: NativePushState) {
        authorizationRequested = true
        authorizationTask = Task { [weak self] in
            guard let self else { return }
            defer { self.authorizationTask = nil; state.configurationChanged() }
            do {
                try await state.notificationAccess.request()
                self.authorization = await state.notificationAccess.status()
            } catch { state.failure = self.recordFailure(error) }
        }
    }

    private var environment: String {
        Bundle.main.object(forInfoDictionaryKey: "SigmoAPNsEnvironment") as? String ?? "development"
    }

    var canContactGateway: Bool { gatewayRetryAt.map { $0 <= now() } ?? true }

    func recordFailure(_ error: Error) -> BackendFailure {
        AppDiagnostics.record(error, category: "push", operation: "push.failed")
        let value = BackendFailure.wrapping(error)
        if value.source == .pushGateway, let deadline = value.retryAt {
            gatewayRetryAt = max(gatewayRetryAt ?? deadline, deadline)
        }
        return value
    }
}
