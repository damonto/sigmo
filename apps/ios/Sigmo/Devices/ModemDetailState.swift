import Foundation
import Observation

struct ModemSIMIdentity: Equatable, Sendable {
    let kind: Modem.SIMKind
    let slot: Int
    let iccid: String

    init(_ modem: Modem) {
        kind = modem.simKind
        slot = modem.sim.slot
        iccid = modem.sim.identifier
    }
}

struct ModemSIMTarget: Equatable, Sendable {
    let identity: ModemSIMIdentity?
    let accessRevision: Int
}

enum ModemReconciliation {
    case inventory, connection
}

@MainActor @Observable
final class ModemDetailState {
    var deletedHistoryProfileID: String?
    let session: BackendSession
    let modemID: String
    private(set) var elements: [SecureElement] = []
    private var automationSummaries: [String: SIMAutomationSummary] = [:]
    @ObservationIgnored private var automationRead = 0
    private(set) var groups: [ESIMProfileGroup] = []
    private(set) var elementsLoaded = false
    private(set) var profilesLoaded = false
    private(set) var loading = false
    private(set) var busy = false
    private(set) var failure: BackendFailure? {
        didSet {
            if let failure, failure != oldValue {
                AppDiagnostics.record(failure, category: "device", operation: "device.failed", backendID: session.id)
            }
        }
    }
    private(set) var elementsFailure: BackendFailure?
    private(set) var profilesFailure: BackendFailure?
    private(set) var message: String?
    @ObservationIgnored private var revision = 0
    @ObservationIgnored private var loadedSIM: ModemSIMIdentity?
    @ObservationIgnored private var profilesLoadedAt = Date.distantPast

    init(session: BackendSession, modemID: String) {
        self.session = session
        self.modemID = modemID
    }
    var modem: Modem? { session.modems.first { $0.id == modemID } }
    var simIdentity: ModemSIMIdentity? { modem.map(ModemSIMIdentity.init) }
    var simTarget: ModemSIMTarget { .init(identity: simIdentity, accessRevision: session.accessRevision) }
    var esim: Bool { modem?.simKind == .euicc }
    var needsSIMUnlock: Bool { modem?.state == "locked" }
    var needsPIN: Bool { modem?.state == "locked" && modem?.unlockSupported == true }
    var canUseWiFi: Bool { session.capabilities?.contains("wifiCalling") == true }
    var canTransfer: Bool { session.capabilities?.contains("esimTransfer") == true }
    var canInstall: Bool { esim && modem?.switching != true && !elements.isEmpty && elementsFailure == nil && !loading && !busy && !needsSIMUnlock }

    func automationSummary(profileID: String, seID: String? = nil) -> SIMAutomationSummary? {
        automationSummaries[SIMAutomationLine.key(profileID: profileID, seID: seID)]
    }

    func refreshAutomationSummaries() async {
        guard session.canAccessDevices, !Task.isCancelled else { return }
        automationRead += 1
        let request = automationRead
        let id = modemID
        do {
            let items = try await session.protectedRequest { api, token in
                try await api.automationSummaries(modemID: id, token: token)
            }
            guard request == automationRead, !Task.isCancelled else { return }
            automationSummaries = Dictionary(
                items.map { (SIMAutomationLine.key(profileID: $0.profileId, seID: $0.seId), $0) },
                uniquingKeysWith: { first, _ in first }
            )
        } catch {
            // Snapshot fields remain available when the optional summary request fails.
        }
    }

    func load(force: Bool = true) async {
        guard !loading else { return }
        await reloadInventory(force: force)
    }

    // After a card write, a pending read may still return the previous profiles.
    func reloadInventory(force: Bool = true) async {
        guard !busy, !Task.isCancelled, session.canAccessDevices else { return }
        revision += 1
        loading = true
        let current = revision
        async let schedules: Void = refreshAutomationSummaries()
        await loadSnapshot(current, force: force)
        // The inventory is usable while the optional summaries are still loading.
        if current == revision { loading = false }
        await schedules
    }

    private func loadSnapshot(_ current: Int, force: Bool = true, reconciliation: ModemReconciliation = .inventory) async {
        guard current == revision, !Task.isCancelled else { return }
        let result = await session.refreshModem(modemID)
        guard current == revision, !Task.isCancelled else { return }
        guard session.canAccessDevices else {
            clear()
            return
        }
        switch result {
        case .refreshed: break
        case .invalidated:
            failure = .local("connection.refreshRequired")
            return
        case .failed(let error):
            failure = error
            if error.status == 404 { clearSIMData() }
            return
        }

        guard modem?.switching != true else { return }
        let identity = simIdentity
        if loadedSIM?.slot != identity?.slot || loadedSIM?.kind != identity?.kind
            || (reconciliation == .connection && loadedSIM != identity) {
            clearSIMData()
        }
        let unchanged = loadedSIM == identity
        loadedSIM = identity
        failure = nil
        guard reconciliation == .inventory else { return }
        guard esim else { return }
        if !force, unchanged, profilesLoaded, elementsLoaded, elementsFailure == nil,
           profilesFailure == nil, Date().timeIntervalSince(profilesLoadedAt) < 30 { return }
        await loadElements(current)
        guard current == revision, !Task.isCancelled else { return }
        guard session.canAccessDevices else {
            clear()
            return
        }
        await loadProfiles(current)
        if current == revision, !session.canAccessDevices { clear() }
    }

    private func loadElements(_ current: Int) async {
        do {
            let id = modemID
            let result = try await session.protectedRequest { api, token in try await api.secureElements(id, token: token) }
            guard current == revision, esim, !Task.isCancelled else { return }
            elements = result.ses
            elementsFailure = nil
            elementsLoaded = true
        } catch {
            if current == revision, !Task.isCancelled {
                elementsFailure = .wrapping(error)
                elementsLoaded = true
            }
        }
    }

    private func loadProfiles(_ current: Int) async {
        do {
            let id = modemID
            let result = try await session.protectedRequest { api, token in try await api.profiles(id, token: token) }
            guard current == revision, esim, !Task.isCancelled else { return }
            groups = result.ses
            profilesFailure = nil
            profilesLoaded = true
            profilesLoadedAt = Date()
        } catch {
            if current == revision, !Task.isCancelled {
                profilesFailure = .wrapping(error)
                profilesLoaded = true
            }
        }
    }

    func clear() {
        revision += 1
        automationRead += 1
        automationSummaries = [:]
        clearSIMData()
        deletedHistoryProfileID = nil
        failure = nil
        message = nil
        loading = false
        busy = false
    }

    private func clearSIMData() {
        loadedSIM = nil
        elements = []
        groups = []
        elementsLoaded = false
        profilesLoaded = false
        elementsFailure = nil
        profilesFailure = nil
    }

    func mutate(reconciliation: ModemReconciliation = .inventory, target: ModemSIMTarget? = nil,
                afterWrite: (@MainActor () async -> Void)? = nil,
                _ operation: @escaping @Sendable (BackendAPI, String?) async throws -> Void) async -> Bool {
        guard !busy, modem?.switching != true, !Task.isCancelled, session.canAccessDevices else { return false }
        guard target == nil || target == simTarget else { return false }
        revision += 1
        let current = revision
        loading = false
        busy = true
        defer {
            if current == revision { busy = false }
        }
        failure = nil
        message = nil
        await session.invalidateModemReads(modemID)
        guard current == revision, !Task.isCancelled, target == nil || target == simTarget else { return false }
        do {
            try await session.protectedRequest { api, token in
                // Token renewal can suspend before a write; recheck the captured target afterwards.
                try await self.checkTarget(target)
                try await operation(api, token)
            }
            guard current == revision, !Task.isCancelled else { return false }
            await session.invalidateModemReads(modemID)
            guard current == revision, !Task.isCancelled else { return false }
            session.invalidateCommunicationLines()
            // Publish follow-up UI before the snapshot refresh, under the same write lock.
            await afterWrite?()
            guard current == revision, !Task.isCancelled else { return false }
            // Keep the write locked until its authoritative snapshot has been reconciled.
            await loadSnapshot(current, reconciliation: reconciliation)
            guard current == revision, !Task.isCancelled else { return false }
            message = String(localized: "detail.saved")
            return true
        } catch {
            guard current == revision else { return false }
            if !session.canAccessDevices {
                clear()
            } else if !Task.isCancelled {
                failure = .wrapping(error)
            }
            return false
        }
    }

    private func checkTarget(_ target: ModemSIMTarget?) throws {
        try Task.checkCancellation()
        guard modem?.switching != true, target == nil || target == simTarget else { throw CancellationError() }
    }

    func unlock(_ pin: String) async -> Bool {
        let id = modemID
        return await mutate { api, token in
            try await api.detailMutation(id, path: ["sim-unlocks"], method: "POST", value: ["pin": pin.trimmingCharacters(in: .whitespacesAndNewlines)], token: token)
        }
    }
    func switchSlot(_ slot: Int) async -> Bool {
        let id = modemID
        return await mutate { api, token in try await api.detailMutation(id, path: ["sim-slot-selection"], method: "PUT", value: ["slot": slot], token: token) }
    }
    func enable(_ profile: ESIMProfile) async -> Bool {
        guard let profile = currentProfile(profile.id), !profile.enabled else { return false }
        let id = modemID
        return await mutate { api, token in try await api.detailMutation(id, path: ["secure-elements", profile.seId, "active-esim-profile"], method: "PUT", value: ["iccid": profile.iccid], token: token) }
    }
    func delete(_ profile: ESIMProfile) async -> Bool {
        guard let profile = currentProfile(profile.id), !profile.enabled else { return false }
        let id = modemID
        let deleted = await mutate(afterWrite: {
            self.removeProfile(profile)
            await self.prepareHistoryAssignment(for: profile.iccid)
        }) { api, token in
            try await api.detailMutation(id, path: ["secure-elements", profile.seId, "esim-profiles", profile.iccid], method: "DELETE", value: ["confirmed": true], token: token)
        }
        guard deleted else { return false }
        // A stale inventory response cannot undo the confirmed deletion.
        removeProfile(profile)
        return true
    }

    private func removeProfile(_ profile: ESIMProfile) {
        for index in groups.indices {
            groups[index].profiles.removeAll { $0.id == profile.id }
        }
    }

    private func prepareHistoryAssignment(for profileID: String) async {
        let current = revision
        deletedHistoryProfileID = nil
        do {
            // The deletion response is authoritative; history lookup must not wait for hardware refresh.
            let lines = try await session.communicationLines()
            guard current == revision, !Task.isCancelled, session.canAccessDevices else { return }
            deletedHistoryProfileID = lines.first { $0.id == profileID && $0.hasAssignableHistory }?.id
        } catch {
            guard current == revision, !Task.isCancelled else { return }
            // History can still be assigned from Messages or Calls after a metadata read failure.
            AppDiagnostics.record(BackendFailure.wrapping(error), category: "communication", operation: "history.load", backendID: session.id)
        }
    }

    static func validNickname(_ value: String) -> Bool {
        let name = value.trimmingCharacters(in: .whitespacesAndNewlines)
        return !name.isEmpty && name.utf8.count <= 64
    }

    func currentProfile(_ id: String) -> ESIMProfile? {
        for group in groups {
            if let profile = group.profiles.first(where: { $0.id == id }) { return profile }
        }
        return nil
    }

    func isActiveProfile(_ id: String) -> Bool {
        guard let profile = currentProfile(id), profile.enabled,
              let identity = simIdentity, identity.kind == .euicc, !identity.iccid.isEmpty else { return false }
        return profile.iccid == identity.iccid
    }

    func rename(_ profile: ESIMProfile, name: String) async -> Bool {
        guard Self.validNickname(name) else { return false }
        let id = modemID
        return await mutate { api, token in
            try await api.detailMutation(id, path: ["secure-elements", profile.seId, "esim-profiles", profile.iccid, "nickname"], method: "PUT",
                                         value: ["nickname": name.trimmingCharacters(in: .whitespacesAndNewlines)], token: token)
        }
    }
    func updateNumber(_ number: String, target: ModemSIMTarget? = nil) async -> Bool {
        let target = target ?? simTarget
        guard target == simTarget else { return false }
        let value = PhoneNumberDisplay.submission(number, regionCode: nil)
        guard !value.isEmpty else { return false }
        let id = modemID
        return await mutate(target: target) { api, token in try await api.detailMutation(id, path: ["msisdn"], method: "PUT", value: ["number": value], token: token) }
    }
    func reminderPath(profile: ESIMProfile?) -> [String]? {
        if let profile { return ["secure-elements", profile.seId, "esim-profiles", profile.iccid, "reminder"] }
        guard let iccid = modem?.sim.identifier, !iccid.isEmpty else { return nil }
        return ["sims", iccid, "reminder"]
    }
    func saveReminder(profile: ESIMProfile?, value: ReminderSubmission?, target: ModemSIMTarget? = nil) async -> Bool {
        let target = target ?? simTarget
        guard target == simTarget else { return false }
        guard let path = reminderPath(profile: profile) else { return false }
        if let value, !value.isValid() {
            failure = .local("detail.invalidReminder")
            return false
        }
        let id = modemID
        return await mutate(target: target) { api, token in
            if let value { try await api.detailMutation(id, path: path, method: "PUT", value: value, token: token) }
            else { try await api.detailMutation(id, path: path, method: "DELETE", token: token) }
        }
    }

}
