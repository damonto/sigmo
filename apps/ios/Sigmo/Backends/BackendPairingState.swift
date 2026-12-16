import Foundation
import Observation

@MainActor @Observable
final class BackendPairingState {
    let id: UUID
    init(id: UUID) { self.id = id }

    private(set) var pairing: LicensePairing?
    private(set) var pairingFailure: BackendFailure? {
        didSet {
            if let pairingFailure, pairingFailure != oldValue {
                AppDiagnostics.record(pairingFailure, category: "auth", operation: "pairing.failed", backendID: id)
            }
        }
    }
    var isCreatingPairing = false

    func createPairing(in session: BackendSession) async {
        guard !Task.isCancelled, !isCreatingPairing, session.serviceActivationAvailable else { return }
        isCreatingPairing = true
        pairingFailure = nil
        await session.action { current in
            defer { if current == session.generation { self.isCreatingPairing = false } }
            do {
                let token = try await session.freshToken()
                let result = try await session.api.createPairing(token: token)
                try session.check(current)
                guard result.expiresAt > session.clock.now() else { throw BackendFailure.local("activation.expired") }
                self.pairing = result
            } catch {
                guard session.isCurrent(current) else { return }
                if await self.recoverActivation(current, in: session) { return }
                guard session.isCurrent(current) else { return }
                self.pairingFailure = .wrapping(error)
            }
        }
    }

    // Finish the current poll on backgrounding; only start new polls in the foreground.
    func observePairing(in session: BackendSession) async {
        await session.action { current in
            while session.foreground, session.isCurrent(current), session.serviceActivationAvailable {
                if self.pairing != nil {
                    await self.pollPairing(current, in: session)
                }
                do { try await session.clock.sleep(.seconds(2)) }
                catch { return }
            }
        }
    }

    private func pollPairing(_ current: Int, in session: BackendSession) async {
        if pairing?.status == "active" {
            _ = await recoverActivation(current, in: session)
            return
        }
        guard let pairing, pairing.status == "pending" else { return }
        if pairing.expiresAt <= session.clock.now() {
            if await recoverActivation(current, in: session) { return }
            guard session.isCurrent(current) else { return }
            self.pairing?.status = "expired"
            return
        }
        do {
            let token = try await session.freshToken()
            let result = try await session.api.pairing(pairing.id, token: token)
            try session.check(current)
            self.pairing = result
            pairingFailure = nil
            if result.status == "active" {
                _ = await recoverActivation(current, in: session)
            }
        } catch {
            guard session.isCurrent(current) else { return }
            // Authorization can succeed even when the pairing response is lost.
            if await recoverActivation(current, in: session) { return }
            guard session.isCurrent(current) else { return }
            let failure = BackendFailure.wrapping(error)
            pairingFailure = failure
            if ["license_pairing_expired", "license_pairing_not_found"].contains(failure.code) {
                self.pairing?.status = "expired"
            }
        }
    }

    private func recoverActivation(_ current: Int, in session: BackendSession) async -> Bool {
        do {
            let token = try await session.freshToken()
            let status = try await session.api.license(token: token)
            guard status.authorized else { return false }
            let app = try await session.api.app(token: token)
            try session.check(current)
            session.activated(app, deviceID: status.deviceId)
            pairingFailure = nil
            await session.refresh(force: true)
            return true
        } catch { return false }
    }
}
