import Foundation
import Observation

@MainActor @Observable
final class BackendAuthenticationState {
    private(set) var authentication: BackendAuthentication = .unknown {
        didSet {
            if authentication != oldValue {
                AppDiagnostics.record("authentication.changed", category: "auth", fields: ["backendID": id.uuidString, "state": authentication.rawValue])
            }
        }
    }
    private(set) var isSendingOTP = false
    private(set) var isVerifyingOTP = false
    private(set) var authFailure: BackendFailure? {
        didSet {
            if let authFailure, authFailure != oldValue {
                AppDiagnostics.record(authFailure, category: "auth", operation: "authentication.failed", backendID: id)
            }
        }
    }
    private(set) var authMethods: AuthMethods?
    private(set) var isBrowserLogin = false
    private(set) var isLoggingOut = false
    var supportsOTP: Bool { authMethods?.mode == "otp" }
    var supportsBrowserLogin: Bool { accessChallenge != nil || authMethods?.mode == "oidc" }
    private var accessChallenge: AccessChallenge?
    @ObservationIgnored private var otpChallenge: String?
    @ObservationIgnored private var credential: SessionCredential?
    @ObservationIgnored private var credentialRefresh: Task<String?, any Error>?
    @ObservationIgnored private var browserLoginTask: Task<Void, Never>?
    @ObservationIgnored private var logoutTask: Task<Void, Never>?
    @ObservationIgnored private let browser: any BrowserAuthenticating
    @ObservationIgnored private let managedAccess: ManagedAccess
    private(set) var resendAvailableAt = Date.distantPast
    @ObservationIgnored private let credentials: BackendCredentials
    @ObservationIgnored private var pendingCredentialRemoval = false

    private let id: UUID

    init(id: UUID, credentials: BackendCredentials, browser: any BrowserAuthenticating, managedAccess: ManagedAccess?) {
        self.id = id
        self.credentials = credentials
        self.browser = browser
        self.managedAccess = managedAccess ?? ManagedAccess(backendID: id)
    }

    func stop() {
        cancelBrowserLogin()
        credentialRefresh?.cancel()
        credentialRefresh = nil
        isSendingOTP = false
        isVerifyingOTP = false
    }

    func discover(in session: BackendSession, generation current: Int) async throws -> String? {
        if pendingCredentialRemoval {
            try credentials.write(id, nil)
            pendingCredentialRemoval = false
        }
        if credential == nil, let saved = try credentials.read(id) {
            credential = try JSONDecoder().decode(SessionCredential.self, from: Data(saved.utf8))
        }
        var token = try await freshToken(in: session)
        let methods = try await session.api.authMethods(token: token)
        try session.check(current)
        authMethods = methods
        // The origin's authentication mode does not describe its Access edge.
        // Keep managed OAuth credentials even when Sigmo itself allows anonymous access.
        let usesManagedAccess = credential?.access != nil
        if methods.mode == "none", !usesManagedAccess {
            try credentials.write(id, nil)
            credential = nil
            token = nil
        }
        if methods.mode != "cloudflare_access", !usesManagedAccess { accessChallenge = nil }
        authentication = methods.mode == "none" && !usesManagedAccess ? .notRequired : (token == nil ? .required : .authenticated)
        return token
    }

    func removeStoredCredential() throws {
        pendingCredentialRemoval = true
        try credentials.write(id, nil)
        pendingCredentialRemoval = false
    }

    func discard() {
        credential = nil
        pendingCredentialRemoval = false
        authentication = .required
    }

    func logout(in session: BackendSession) async {
        if let logoutTask { await logoutTask.value; return }
        isLoggingOut = true
        // The session owns revocation even when publishing the logged-out state
        // removes the initiating button, or the caller leaves the page.
        let task = Task {
            await performLogout(in: session)
            isLoggingOut = false
            logoutTask = nil
        }
        logoutTask = task
        await task.value
    }

    private func performLogout(in session: BackendSession) async {
        var saved = credential
        // Stop operations immediately. An expired access token must be refreshed
        // before revocation, otherwise its still-valid refresh token would survive logout.
        session.stop()
        let current = session.generation
        session.cancelCallRequests()
        authentication = .required
        session.clearDevices()
        do {
            if let current = saved, current.access == nil {
                if let expiry = current.sessionExpiresAt, expiry <= session.clock.now() { saved = nil }
                else { _ = try await freshToken(in: session); saved = credential }
            }
        } catch {
            guard current == session.generation else { return }
            let remoteFailure = BackendFailure.wrapping(error)
            do { try session.removeCredentials() } catch { authFailure = .wrapping(error); return }
            authFailure = remoteFailure
            return
        }
        guard current == session.generation else { return }
        do { try session.removeCredentials() }
        catch { authFailure = .wrapping(error); return }
        let revision = session.accessRevision
        do {
            if let saved {
                if saved.access != nil { try await managedAccess.revoke(saved) }
                else { try await session.api.revokeSession(token: saved.accessToken) }
            }
            guard revision == session.accessRevision else { return }
            authFailure = nil
            session.clearConnectionFailure()
        } catch {
            guard revision == session.accessRevision else { return }
            let remoteFailure = BackendFailure.wrapping(error)
            authFailure = remoteFailure
        }
    }

    func revoke(in session: BackendSession, challenge: AccessChallenge?) {
        if let challenge { accessChallenge = challenge }
        do { try session.removeCredentials(); authFailure = nil }
        catch { authFailure = .wrapping(error) }
    }

    static func requiresLogin(_ error: Error) -> Bool {
        error is AccessChallenge || (error as? BackendFailure)?.isLocalAuthenticationFailure == true
    }

    private func saveCredential(_ value: SessionCredential) throws {
        let encoder = JSONEncoder()
        encoder.outputFormatting = .sortedKeys
        let data = try encoder.encode(value)
        try credentials.write(id, String(decoding: data, as: UTF8.self))
        credential = value
        pendingCredentialRemoval = false
    }

    func freshToken(in session: BackendSession) async throws -> String? {
        if let credentialRefresh { return try await credentialRefresh.value }
        guard let saved = credential else { return nil }
        if saved.expiresAt.timeIntervalSince(session.clock.now()) > 60 { return saved.accessToken }
        let current = session.generation
        let task = Task<String?, any Error> {
            if let expiry = saved.sessionExpiresAt, expiry <= session.clock.now() {
                throw BackendFailure.local("status.loginRequired")
            }
            guard let refresh = saved.refreshToken else { throw BackendFailure.local("status.loginRequired") }
            let next: SessionCredential
            if saved.access != nil { next = try await managedAccess.refresh(saved) }
            else { next = try await session.api.refreshSession(refresh).credential() }
            try session.check(current)
            try saveCredential(next)
            return next.accessToken
        }
        credentialRefresh = task
        defer { if current == session.generation { credentialRefresh = nil } }
        do { return try await task.value }
        catch {
            // A lost refresh response has an unknown outcome. Never replay a rotating credential.
            // A connection that could not be established did not rotate the
            // credential. Timeouts and lost connections still have unknown outcomes.
            if session.isCurrent(current), BackendFailure.wrapping(error).transportCode != .notConnectedToInternet {
                if !session.handleAuthenticationFailure(error) { session.revokeAccess() }
            }
            throw error
        }
    }

    func loginWithBrowser(in session: BackendSession) async {
        guard !Task.isCancelled, !isLoggingOut, supportsBrowserLogin else { return }
        if let browserLoginTask { await browserLoginTask.value; return }
        session.stop()
        let current = session.generation
        isBrowserLogin = true
        authFailure = nil
        // The session owns login and its final refresh, even when authentication
        // changes remove the initiating button or the caller leaves the page.
        let task = Task { await performBrowserLogin(current, in: session) }
        browserLoginTask = task
        await task.value
    }

    func cancelBrowserLogin() {
        browserLoginTask?.cancel()
        browserLoginTask = nil
        browser.cancel()
        isBrowserLogin = false
    }

    /// Opens an OIDC configuration test without changing the current application session.
    func openAuthenticationTest(_ target: URL) async throws -> URL {
        try Task.checkCancellation()
        return try await browser.open(target)
    }

    private func performBrowserLogin(_ current: Int, in session: BackendSession) async {
        defer {
            if current == session.generation {
                isBrowserLogin = false
                browserLoginTask = nil
            }
        }
        do {
            let proof = try LoginProof()
            let next: SessionCredential
            if let challenge = accessChallenge {
                let registration = try await managedAccess.register(challenge, backend: session.api.address)
                try session.check(current)
                let callback = try await browser.open(managedAccess.authorizationURL(registration, proof: proof))
                try session.check(current)
                let code = try proof.code(from: callback)
                next = try await managedAccess.exchange(registration, code: code, proof: proof)
            } else {
                let target = try await session.api.browserLogin(proof)
                try session.check(current)
                let callback = try await browser.open(target)
                try session.check(current)
                let code = try proof.code(from: callback)
                next = try await session.api.completeBrowserLogin(code: code, proof: proof).credential()
            }
            try session.check(current)
            try saveCredential(next)
            authentication = .authenticated
            await session.refreshConnection(force: true)
        } catch is CancellationError {
            // Closing the browser leaves the connection ready for another login.
        } catch {
            if session.isCurrent(current) { authFailure = .wrapping(error) }
        }
    }

    func sendOTP(in session: BackendSession) async {
        guard !Task.isCancelled, !isLoggingOut, !isSendingOTP, supportsOTP, session.clock.now() >= resendAvailableAt, authentication == .required else { return }
        isSendingOTP = true
        authFailure = nil
        await session.action { current in
            defer { if current == session.generation { self.isSendingOTP = false } }
            do {
                let challenge = try await session.api.sendOTP()
                try session.check(current)
                self.otpChallenge = challenge.id
                self.resendAvailableAt = session.clock.now().addingTimeInterval(60)
            } catch {
                guard session.isCurrent(current) else { return }
                let failure = BackendFailure.wrapping(error)
                if failure.status == 429 { self.resendAvailableAt = session.clock.now().addingTimeInterval(60) }
                self.authFailure = failure
            }
        }
    }

    func verifyOTP(_ code: String, in session: BackendSession) async {
        guard !Task.isCancelled, !isLoggingOut, !isVerifyingOTP, let challenge = otpChallenge, supportsOTP, code.count == 6, code.utf8.allSatisfy({ (48...57).contains($0) }) else { return }
        // Cancel earlier reads before a new credential can become authoritative.
        session.stop()
        isVerifyingOTP = true
        authFailure = nil
        await session.action { current in
            defer { if current == session.generation { self.isVerifyingOTP = false } }
            do {
                let tokens = try await session.api.verifyOTP(code, challenge: challenge)
                try session.check(current)
                try self.saveCredential(tokens.credential())
                self.otpChallenge = nil
                self.authentication = .authenticated
                await session.refresh(force: true)
            } catch {
                guard session.isCurrent(current) else { return }
                self.authFailure = .wrapping(error)
            }
        }
    }
}
