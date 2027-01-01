import Foundation
import Observation

enum BackendLicense: String { case unknown, unlicensed, authorized, unavailable }
enum BackendAuthentication: String { case unknown, notRequired, required, authenticated }

@MainActor @Observable
final class BackendSession: Identifiable {
    let transferRequests = PeerTransferRequestsState()
    private let cache = BackendCommunicationCache()
    private let devices = BackendDeviceState()
    let unread = BackendUnreadState()
    private let activation: BackendPairingState
    private let requests = BackendRequestScope()
    private let callRequests = BackendRequestScope()

    var modems: [Modem] { devices.modems }
    var hasLoadedModems: Bool { devices.hasLoadedModems }
    var lastRefresh: Date? { devices.lastRefresh }
    var detailFailures: [String: BackendFailure] { devices.detailFailures }
    var refreshingDetails: Set<String> { devices.refreshingDetails }
    var pairing: LicensePairing? { activation.pairing }
    var pairingFailure: BackendFailure? { activation.pairingFailure }
    var isCreatingPairing: Bool { activation.isCreatingPairing }
    var unreadCounts: [String: Int] { unread.unreadCounts }
    var unreadMessageCount: Int { unread.unreadMessageCount }
    var communicationBackendID: String { unread.communicationBackendID }
    var savedContacts: [SigmoContact] { cache.savedContacts }

    private(set) var configuration: BackendConfiguration
    nonisolated let id: UUID
    // A saved connection ID survives endpoint changes; a live session never does.
    nonisolated let incarnationID = UUID()
    private(set) var license: BackendLicense = .unknown
    var isDemo: Bool { api.isDemo }
    private let auth: BackendAuthenticationState
    var authentication: BackendAuthentication { auth.authentication }
    var isSendingOTP: Bool { auth.isSendingOTP }
    var isVerifyingOTP: Bool { auth.isVerifyingOTP }
    var authFailure: BackendFailure? { auth.authFailure }
    var authMethods: AuthMethods? { auth.authMethods }
    var isBrowserLogin: Bool { auth.isBrowserLogin }
    var isLoggingOut: Bool { auth.isLoggingOut }
    var supportsOTP: Bool { auth.supportsOTP }
    var supportsBrowserLogin: Bool { auth.supportsBrowserLogin }
    var resendAvailableAt: Date { auth.resendAvailableAt }

    private(set) var information: AppInformation?
    private(set) var licenseDeviceID = ""
    private(set) var capabilities: Set<String>?
    private(set) var capabilityFailure: BackendFailure? {
        didSet {
            if let capabilityFailure, capabilityFailure != oldValue {
                AppDiagnostics.record(capabilityFailure, category: "backend", operation: "capabilities.failed", backendID: id)
            }
        }
    }
    private(set) var failure: BackendFailure? {
        didSet {
            if let failure, failure != oldValue {
                AppDiagnostics.record(failure, category: "backend", operation: "refresh.failed", backendID: id)
            }
        }
    }
    private(set) var isRefreshing = false
    private(set) var nextRefresh = Date.distantPast

    @ObservationIgnored let api: BackendAPI
    @ObservationIgnored let clock: BackendClock
    @ObservationIgnored let gate: RefreshGate
    @ObservationIgnored private(set) var generation = 0
    @ObservationIgnored private var refreshTask: Task<Void, Never>?
    @ObservationIgnored private var actionTasks: [UUID: Task<Void, Never>] = [:]
    @ObservationIgnored private var failures = 0
    private(set) var accessRevision = 0

    init(configuration: BackendConfiguration, credentials: BackendCredentials = .keychain,
         api: BackendAPI? = nil, clock: BackendClock = BackendClock(), gate: RefreshGate = RefreshGate(),
         browser: any BrowserAuthenticating = BrowserAuthentication(), managedAccess: ManagedAccess? = nil) {
        self.id = configuration.id
        self.activation = BackendPairingState(id: configuration.id)
        self.configuration = configuration
        self.auth = BackendAuthenticationState(id: configuration.id, credentials: credentials, browser: browser, managedAccess: managedAccess)
        self.api = api ?? BackendAPI(configuration: configuration)
        self.clock = clock
        self.gate = gate
    }

    var statusKey: String {
        if let failure { return failure.isNetwork ? "status.offline" : "status.unavailable" }
        if authentication == .required { return "status.loginRequired" }
        if isOnline { return "status.online" }
        return isRefreshing ? "status.connecting" : "status.notConnected"
    }

    var serviceActivationAvailable: Bool { license == .unlicensed && !licenseDeviceID.isEmpty }

    var activationReady: Bool {
        license == .authorized && information != nil && failure == nil && !isRefreshing
    }

    var foreground = true

    var canAccessDevices: Bool {
        authentication == .authenticated || authentication == .notRequired
    }

    // A refresh keeps a usable snapshot online until it fails or access is revoked.
    var isOnline: Bool {
        canAccessDevices && hasLoadedModems && failure == nil
    }

    func rename(_ name: String) {
        configuration.name = name
    }

    func refresh(force: Bool = false) async {
        // Browser presentation can reactivate the scene. An unauthenticated
        // discovery request would revoke access and cancel that same login.
        guard !isBrowserLogin else { return }
        await refreshConnection(force: force)
    }

    func refreshConnection(force: Bool) async {
        guard !Task.isCancelled, !isLoggingOut else { return }
        if let refreshTask { await refreshTask.value; return }
        guard force || clock.now() >= nextRefresh else { return }
        let current = generation
        isRefreshing = true
        let task = Task { [weak self] in
            guard let self else { return }
            do {
                try await gate.run { await self.load(current) }
            } catch { /* Cancellation of queued refresh work has no user-visible error. */ }
            if current == generation {
                isRefreshing = false
                refreshTask = nil
            }
        }
        refreshTask = task
        await withTaskCancellationHandler { await task.value } onCancel: { task.cancel() }
    }

    private func load(_ current: Int) async {
        do {
            let token = try await auth.discover(in: self, generation: current)
            do {
                let status = try await api.license(token: token)
                try check(current)
                licenseDeviceID = status.deviceId
                license = status.authorized ? .authorized : .unlicensed
            } catch {
                try check(current)
                let problem = BackendFailure.wrapping(error)
                if problem.isLocalAuthenticationFailure { throw error }
                license = .unavailable
            }
            let app = try await api.app(token: token)
            try check(current)
            information = app
            do {
                let features = try await api.capabilities(token: token)
                try check(current)
                capabilities = features
                capabilityFailure = nil
            } catch {
                try check(current)
                capabilities = nil
                capabilityFailure = .wrapping(error)
            }
            if authentication == .required {
                clearDevices()
                failure = nil
                finishRefresh()
                return
            }
            guard try await devices.load(in: self, token: token, generation: current) else { return }
            unread.retain(modems)
            failure = nil
            finishRefresh()
            await refreshUnreadCounts()
        } catch {
            guard isCurrent(current) else { return }
            if handleAuthenticationFailure(error) {
                failure = nil
                finishRefresh()
                return
            }
            failure = .wrapping(error)
            failures += 1
            nextRefresh = clock.now().addingTimeInterval([30.0, 60, 120][min(failures - 1, 2)])
        }
    }

    private func finishRefresh() {
        failures = 0
        nextRefresh = clock.now().addingTimeInterval(30)
    }

    func stop() {
        generation += 1
        auth.stop()
        refreshTask?.cancel()
        refreshTask = nil
        for task in actionTasks.values { task.cancel() }
        actionTasks.removeAll()
        requests.cancel()
        devices.stop()
        isRefreshing = false
        activation.isCreatingPairing = false
    }

    func removeCredentials() throws {
        discardCredentials()
        try auth.removeStoredCredential()
    }

    // Configuration commits use this after removing credentials from storage.
    // Keeping invalidation separate permits a failed file write to restore the
    // Keychain item without interrupting the still-configured live session.
    func discardCredentials() {
        stop()
        accessRevision += 1
        callRequests.cancel()
        auth.discard()
        clearDevices()
    }

    func cancelCallRequests() { callRequests.cancel() }
    func clearConnectionFailure() { failure = nil }
    func logout() async { await auth.logout(in: self) }
    func sendOTP() async { await auth.sendOTP(in: self) }
    func verifyOTP(_ code: String) async { await auth.verifyOTP(code, in: self) }
    func loginWithBrowser() async { await auth.loginWithBrowser(in: self) }
    func cancelBrowserLogin() { auth.cancelBrowserLogin() }
    func openAuthenticationTest(_ target: URL) async throws -> URL { try await auth.openAuthenticationTest(target) }
    func freshToken() async throws -> String? { try await auth.freshToken(in: self) }

    func revokeAccess(challenge: AccessChallenge? = nil) {
        auth.revoke(in: self, challenge: challenge)
        nextRefresh = clock.now().addingTimeInterval(30)
    }

    @discardableResult
    func handleAuthenticationFailure(_ error: Error) -> Bool {
        guard BackendAuthenticationState.requiresLogin(error) else { return false }
        revokeAccess(challenge: error as? AccessChallenge)
        failure = nil
        return true
    }

    // Cancel only the previous refresh. Unrelated settings operations keep their
    // own lifetime, while this refresh must observe the just-committed settings.
    func refreshAfterSettingsChange() async {
        guard !Task.isCancelled else { return }
        if let refreshTask {
            refreshTask.cancel()
            await refreshTask.value
        }
        guard !Task.isCancelled else { return }
        await refresh(force: true)
    }

    // Settings share this session's credential and invalidation boundary. A late
    // response after logout or address changes is never published.
    func protectedRequest<Value: Sendable>(
        _ operation: @escaping @Sendable (BackendAPI, String?) async throws -> Value
    ) async throws -> Value {
        try await requests.run(in: self, operation)
    }

    // Calls follow the credential lifetime instead of the refresh generation.
    // Authentication changes cancel them and reject late cross-account results.
    func callRequest<Value: Sendable>(
        _ operation: @escaping @Sendable (BackendAPI, String?) async throws -> Value
    ) async throws -> Value {
        try await callRequests.run(in: self, operation)
    }

    func clearDevices() {
        cache.clearCommunicationCache()
        devices.clear()
        unread.clear()
    }

    func refreshUnreadCounts(after badge: MessageBadge? = nil) async {
        await unread.refresh(in: self, after: badge)
    }

    func invalidateModemReads(_ id: String) async { await devices.invalidateModemReads(id) }

    @discardableResult
    func refreshModem(_ id: String) async -> ModemRefreshResult {
        await devices.refreshModem(id, in: self)
    }

    func refreshWhileSwitching(_ id: String) async {
        let current = generation
        func stillSwitching() -> Bool {
            isCurrent(current) && foreground && canAccessDevices
                && modems.contains { $0.id == id && $0.switching == true }
        }
        var delay: Duration = .seconds(2)
        while stillSwitching() {
            do { try await clock.sleep(delay) } catch { return }
            guard stillSwitching() else { return }
            switch await refreshModem(id) {
            case .failed: delay = .seconds(5)
            // A write may invalidate this read while the same SIM switch is still in progress.
            case .invalidated, .refreshed: delay = .seconds(2)
            }
        }
    }

    func createPairing() async { await activation.createPairing(in: self) }
    func observePairing() async { await activation.observePairing(in: self) }

    func activated(_ app: AppInformation, deviceID: String) {
        information = app
        license = .authorized
        licenseDeviceID = deviceID
    }

    func clearCommunicationCache() { cache.clearCommunicationCache() }
    func invalidateCommunicationLines() { cache.invalidateCommunicationLines() }
    func refreshContacts(force: Bool = false) async throws { try await cache.refreshContacts(in: self, force: force) }
    func communicationLines() async throws -> [CommunicationLine] { try await cache.communicationLines(in: self) }
    func contacts(matching number: String) -> [SigmoContact] { cache.contacts(matching: number) }
    func contact(for number: String) -> SigmoContact? { cache.contact(for: number) }

    func action(_ operation: @escaping @MainActor (Int) async -> Void) async {
        let task = startAction(operation)
        await withTaskCancellationHandler { await task.value } onCancel: { task.cancel() }
    }

    // A submitted write can require a final read after its initiating view disappears.
    // The session still cancels the task on logout, endpoint replacement or shutdown.
    func startAction(_ operation: @escaping @MainActor (Int) async -> Void) -> Task<Void, Never> {
        let id = UUID()
        let current = generation
        let task = Task {
            defer { self.actionTasks[id] = nil }
            await operation(current)
        }
        actionTasks[id] = task
        return task
    }

    func isCurrent(_ value: Int) -> Bool { value == generation && !Task.isCancelled }
    func check(_ value: Int) throws {
        guard isCurrent(value) else { throw CancellationError() }
    }
}
