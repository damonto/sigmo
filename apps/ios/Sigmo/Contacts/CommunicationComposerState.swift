import Foundation
import Observation

@MainActor @Observable
final class CommunicationComposerState {
    let session: BackendSession
    let calling: Bool
    let fixedModemID: String?
    private let originalModemID: String?
    var number: String
    var text = ""
    var selectedID = ""
    var failure: BackendFailure?
    private(set) var modems: [Modem] = []
    private(set) var unavailable = false
    private(set) var busy = false
    @ObservationIgnored private var revision = 0
    private var explicitModemID: String?

    init(session: BackendSession, action: CommunicationAction) {
        self.session = session
        number = action.number
        calling = action.calling
        fixedModemID = action.modemID
        originalModemID = action.modemID ?? action.preferredModemID
    }
    var availableModems: [Modem] { modems.filter { fixedModemID == nil || $0.id == fixedModemID } }
    var selected: Modem? { availableModems.first { $0.id == selectedID } }
    var canSubmit: Bool { selected != nil && !number.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && (calling || !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty) && !busy }
    static func choose(modems: [Modem], originalID: String) -> String {
        if modems.contains(where: { $0.id == originalID }) { return originalID }
        return modems.count == 1 ? modems[0].id : ""
    }
    func load() async {
        revision += 1
        let current = revision
        do {
            let devices = try await session.protectedRequest { api, token in try await api.modems(token: token) }
            guard current == revision, !Task.isCancelled else { return }
            modems = devices
            let preferred = explicitModemID ?? originalModemID ?? ""
            selectedID = Self.choose(modems: availableModems, originalID: preferred)
            unavailable = !preferred.isEmpty && !availableModems.contains { $0.id == preferred }
            failure = nil
        } catch { if current == revision, !Task.isCancelled { failure = .wrapping(error) } }
    }
    func selectModem(_ id: String) {
        explicitModemID = id
        selectedID = id
        if !id.isEmpty { unavailable = false }
    }
    // The user chooses a modem; expectedProfileId still protects the short submit race.
    func currentModem() async -> Modem? {
        guard let id = selected?.id else { return nil }
        let result = await session.refreshModem(id)
        guard !Task.isCancelled, session.canAccessDevices,
              case .refreshed = result,
              let modem = session.modems.first(where: { $0.id == id }),
              !modem.sim.identifier.isEmpty, modem.state != "locked" else {
            await load()
            failure = .local("communication.modemUnavailable")
            return nil
        }
        return modem
    }
    func send() async -> Bool {
        guard canSubmit, !Task.isCancelled else { return false }
        let recipient = PhoneNumberDisplay.submission(number, regionCode: nil)
        guard !recipient.isEmpty else { failure = .local("apiError.invalid_recipient"); return false }
        let draft = text
        busy = true
        failure = nil
        defer { busy = false }
        guard let modem = await currentModem() else { return false }
        let submission = SMSSubmission(to: recipient, text: draft, expectedProfileId: modem.sim.identifier)
        do {
            _ = try await session.protectedRequest { api, token in try await api.sendMessage(modemID: modem.id, submission: submission, token: token) }
            guard !Task.isCancelled else { return false }
            if text == draft { text = "" }
            return true
        } catch {
            let error = BackendFailure.wrapping(error)
            failure = error.unconfirmedMessageSend || Task.isCancelled ? .local("messages.resultUnknown") : error
            return false
        }
    }
}
