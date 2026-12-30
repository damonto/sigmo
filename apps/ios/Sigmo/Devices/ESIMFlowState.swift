import Foundation
import Observation

@MainActor @Observable
final class ESIMFlowState: Identifiable {

    let id = UUID()
    let detail: ModemDetailState
    let seID: String
    var input = LPAInput()
    private let selection = ESIMTransferSourceState()
    private let transport = ESIMFlowSession()
    private var transition = ESIMFlowTransition()
    var phase: ESIMFlowPhase { transition.step.phase }
    var stage: String { transition.stage }
    var confirmation: String {
        get { transition.confirmation }
        set { transition.confirmation = newValue }
    }
    var response: String {
        get { transition.response }
        set { transition.response = newValue }
    }
    var sourceIMEI: String {
        get { selection.sourceIMEI }
        set { selection.sourceIMEI = newValue }
    }
    var remoteAddress = ""
    private(set) var remoteSigmo = false
    private(set) var remoteSubmitted = false
    private(set) var transfer = false
    private(set) var failure: BackendFailure? {
        didSet {
            if let failure, failure != oldValue {
                AppDiagnostics.record(failure, category: "esim", operation: "esim.failed", backendID: detail.session.id)
            }
        }
    }
    private(set) var busy = false
    private(set) var notificationPending = false
    private(set) var recordNotSaved = false
    var stepID: UUID { transition.stepID }
    var sending: Bool { transition.sending }
    private(set) var cancelling = false
    private(set) var discoveries: [ESIMDiscovery]?
    private(set) var didDiscover = false
    var sources: [TransferSource] { selection.sources }
    var source: TransferSource? { selection.source }
    var profiles: [TransferProfile] { selection.profiles }
    var selectedProfile: TransferProfile? { selection.selectedProfile }
    private(set) var ccidError: String?
    var preview: ESIMPreview? { transition.preview }
    var prompt: TransferPrompt? { transition.step.prompt }
    var deletionICCID: String { transition.step.deletionICCID }
    var websheet: CarrierWebsheet? { transition.step.websheet }
    var websheetURL: URL? { transition.step.websheetURL }
    var runID: UUID? { transport.runID }
    @ObservationIgnored private var revision = 0
    @ObservationIgnored private let smartCards: SmartCardAccess
    @ObservationIgnored private var remoteCard: RemoteAPDUSession?
    @ObservationIgnored private var stopReaderObservation: (() -> Void)?

    init(detail: ModemDetailState, seID: String, smartCards: SmartCardAccess? = nil) {
        self.detail = detail
        self.seID = seID
        self.smartCards = smartCards ?? (detail.session.isDemo ? .demo : .system)
        if detail.session.isDemo { sourceIMEI = "490154203237518"; confirmation = "123456" }
    }
    var validSE: Bool { detail.elements.contains { $0.id == seID } }

    var canStart: Bool {
        phase == .form && validSE && input.valid && !busy
    }

    var canTransfer: Bool {
        phase == .profiles && validSE && !busy && selection.ready
    }

    func discover() async {
        guard phase == .form, validSE, !busy, !didDiscover, !Task.isCancelled else { return }
        // One lookup belongs to each Add eSIM attempt, before presenting its setup flow.
        didDiscover = true
        busy = true
        failure = nil
        discoveries = nil
        let current = revision
        let id = detail.modemID
        let se = seID
        defer {
            if current == revision { busy = false }
        }
        do {
            let values = try await detail.session.protectedRequest { api, token in try await api.discoverProfiles(id, seID: se, token: token) }
            guard current == revision, !Task.isCancelled else { return }
            discoveries = values
        } catch {
            report(error, current: current)
        }
    }

    func selectDiscovery(_ value: ESIMDiscovery) {
        input = LPAInput(smdp: LPAInput.compact(value.address), activationCode: value.eventId)
    }

    func loadSources() async {
        guard !phase.running, detail.canTransfer, validSE, !busy else { return }
        closeRemoteCard()
        remoteSigmo = false
        busy = true
        failure = nil
        discoveries = nil
        let current = revision
        let id = detail.modemID
        defer {
            if current == revision { busy = false }
        }
        do {
            let result = try await detail.session.protectedRequest { api, token in try await api.transferSources(id, token: token) }
            guard current == revision, !Task.isCancelled else { return }
            selection.sources = result.sources
            refreshLocalReaders()
            if stopReaderObservation == nil {
                stopReaderObservation = smartCards.observe { [weak self] in self?.refreshLocalReaders() }
            }
            ccidError = result.ccidError
            transfer = true
            // Changing the step removes its initiating button and cancels that button's task.
            // Publish the destination only after the read has completed.
            transition.step = .sources
        } catch { report(error, current: current) }
    }

    func selectSource(_ value: TransferSource) {
        guard !remoteSigmo, phase == .sources, !busy else { return }
        guard value.type != "client_ccid" || sources.contains(where: { $0.key == value.key && $0.cardPresent == true }) else { return }
        closeRemoteCard()
        selection.select(value, modemID: detail.modemID)
        transition.step = .profiles
        failure = nil
    }

    func loadProfiles() async {
        guard !remoteSigmo, phase == .profiles, let source, !busy,
              !source.requiresSourceImei || !selection.imei.isEmpty else { return }
        busy = true
        failure = nil
        selection.clearProfiles()
        let current = revision
        let id = detail.modemID
        let imei = selection.imei
        defer {
            if current == revision { busy = false }
        }
        do {
            let result: [TransferProfile]
            if source.type == "client_ccid" {
                result = try await loadLocalProfiles(source: source, imei: imei)
            } else {
                result = try await detail.session.protectedRequest { api, token in try await api.transferProfiles(id, source: source, imei: imei, token: token) }
            }
            guard current == revision, !Task.isCancelled,
                  self.source == source, selection.imei == imei else { return }
            selection.receive(result, imei: imei)
        } catch {
            guard self.source == source, selection.imei == imei else { return }
            report(error, current: current)
        }
    }

    func selectProfile(_ value: TransferProfile) {
        guard !remoteSigmo, phase == .profiles, !busy else { return }
        selection.selectProfile(value)
    }

    func backToForm() {
        guard !phase.running else { return }
        if remoteSigmo { interrupt(); remoteSigmo = false }
        stopReaderObservation?()
        stopReaderObservation = nil
        closeRemoteCard()
        revision += 1
        transport.interrupt()
        busy = false
        transfer = false
        transition.step = .form
        failure = nil
        discoveries = nil
    }

    func applyLPA() {
        guard var parsed = LPAInput.parse(input.smdp) else { return }
        parsed.confirmationCode = input.confirmationCode
        input = parsed
    }

    func showRemoteAddress() {
        guard phase == .form, validSE, detail.canTransfer else { return }
        remoteSigmo = true
        transfer = true
        remoteSubmitted = false
        transition.step = .remoteAddress
    }

    func connectRemote() {
        guard phase == .remoteAddress, !remoteAddress.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return }
        selection.sources = []
        selection.select(nil, modemID: detail.modemID)
        prepare()
    }

    func startDownload() {
        applyLPA()
        guard canStart, !phase.running else { return }
        transfer = false
        prepare()
    }

    func startTransfer() {
        guard !remoteSigmo, canTransfer, detail.canTransfer, !phase.running else { return }
        if source?.type == "client_ccid", remoteCard?.closed != false {
            failure = .local("detail.remoteCardInterrupted")
            return
        }
        transfer = true
        prepare()
    }

    private func prepare() {
        notificationPending = false
        recordNotSaved = false
        revision += 1
        busy = false
        cancelling = false
        failure = nil
        transition.start()
        transport.prepare()
    }

    func run() async {
        guard let runID, phase == .connecting, transport.claim(runID) else { return }
        let current = revision
        let id = detail.modemID
        let isTransfer = transfer
        let path = ["modems", id, isTransfer ? "esim-transfers" : "esim-downloads", "sessions"]
        var start = ESIMClientMessage(type: "start", seId: seID)
        if remoteSigmo {
            start = ESIMClientMessage(type: "source", seId: seID, sourceType: "sigmo", sourceUrl: remoteAddress.trimmingCharacters(in: .whitespacesAndNewlines), version: ESIMFlowProtocol.peerVersion)
        } else if isTransfer {
            start.sourceType = source?.type
            start.sourceId = source?.id
            start.profileId = selectedProfile?.id
            start.sourceImei = selection.imei
        } else {
            start.smdp = LPAInput.compact(input.smdp)
            start.activationCode = LPAInput.compact(input.activationCode)
            start.confirmationCode = input.confirmationCode.trimmingCharacters(in: .whitespacesAndNewlines)
        }
        let data: Data
        do {
            data = try JSONEncoder().encode(start)
        } catch {
            report(error, current: current)
            transition.step = .failed
            return
        }
        input = LPAInput()
        let local = remoteCard
        do {
            try await transport.run(runID, session: detail.session, modemID: id, path: path, data: data, local: local) { event in
                guard self.runID == runID, self.detail.session.canAccessDevices else { throw CancellationError() }
                try self.consume(event)
                return !self.phase.running
            }
        } catch {
            guard current == revision, self.runID == runID, phase != .completed else { return }
            if cancelling {
                transition.step = .cancelled
            } else {
                transition.step = .failed
                if remoteSigmo { failure = .local(remoteSubmitted ? "peer.uncertain" : "peer.failed") }
                else if local != nil { failure = .local("detail.remoteCardInterrupted") }
                else { failure = Task.isCancelled || error is CancellationError ? .local("detail.interrupted") : .wrapping(error) }
            }
        }
        if current == revision, !Task.isCancelled, !cancelling { await reconcile() }
    }

    func consume(_ event: ESIMServerMessage) throws {
        guard phase.running else { return }
        if cancelling {
            if event.type == "completed" || event.type == "error" { transition.step = .cancelled }
            return
        }
        let validated = try ESIMFlowProtocol.validate(event, transfer: transfer, remote: remoteSigmo,
                                                      submitted: remoteSubmitted, api: detail.session.api)
        if case .source(let profile) = validated {
            selection.selectedProfile = profile
            remoteSubmitted = true
        }
        if case .failed(let error) = validated { failure = error }
        transition.apply(validated, transfer: transfer)
        if phase == .completed || phase == .failed {
            notificationPending = event.notificationPending == true
            recordNotSaved = event.recordNotSaved == true
        }
    }

    func send(_ message: ESIMClientMessage) async {
        guard !Task.isCancelled, let socket = transport.socket, phase.running, !sending, !cancelling, detail.session.canAccessDevices else { return }
        let step = stepID
        transition.sending = true
        defer { if step == stepID { transition.sending = false } }
        do {
            try await socket.send(JSONEncoder().encode(message))
            guard step == stepID, !Task.isCancelled, !cancelling else { return }
            if message.type != "cancel" { transition.step = .progress }
        } catch {
            guard step == stepID, !Task.isCancelled, !cancelling else { return }
            transition.step = .failed
            failure = .wrapping(error)
            socket.close()
        }
    }

    func completeWebsheet(_ callback: CarrierCallback, delivery: CarrierCallbackDelivery.Status = .native) async {
        guard delivery != .failed else { return }
        guard !Task.isCancelled, let websheet, !sending, !cancelling else { return }
        let step = stepID
        transition.sending = true
        defer { if step == stepID { transition.sending = false } }
        do {
            if delivery == .native {
                try await detail.session.protectedRequest { api, token in try await api.carrierCallback(websheet.id, callback: callback, token: token) }
            }
            guard step == stepID, !Task.isCancelled, !cancelling else { return }
            // These ODSA callbacks keep the carrier page open during download and status checks.
            let event = (callback.event ?? callback.method ?? "").lowercased()
            let intermediate: Set<String> = [
                "deletetoken", "checkprofileservicestatus", "profilereadywithactivationcode", "profilereadywithdefaultsmdp"
            ]
            if intermediate.contains(event) { return }
            transition.step = .progress
        } catch {
            guard step == stepID, !Task.isCancelled, !cancelling else { return }
            failure = .wrapping(error)
        }
    }

    func cancel(gracePeriod: Duration = .seconds(15)) async {
        guard !cancelling else { return }
        let current = revision
        // Once confirmation is in flight, a second confirm cannot undo it.
        let rejectPreview = phase == .preview && !transfer && !sending
        cancelling = true
        failure = nil
        await transport.cancel(rejectPreview: rejectPreview, gracePeriod: gracePeriod)
        // A suspended cancellation owns its original session, never a replacement run.
        guard current == revision else { return }
        transition.step = .cancelled
        interrupt()
        await reconcile()
    }

    func interrupt() {
        revision += 1
        stopReaderObservation?()
        stopReaderObservation = nil
        closeRemoteCard()
        transport.interrupt()
        input = LPAInput()
        confirmation = ""
        response = ""
        busy = false
        if phase.running {
            transition.step = cancelling ? .cancelled : .failed
            if !cancelling { failure = .local("detail.interrupted") }
        }
        cancelling = false
    }

    func reconcile() async {
        let current = revision
        let sourceID = transfer && !remoteSigmo && source?.type == "modem" ? source?.id : nil
        await detail.session.invalidateModemReads(detail.modemID)
        guard current == revision, !Task.isCancelled else { return }
        await detail.load()
        guard current == revision, !Task.isCancelled else { return }
        if let sourceID, sourceID != detail.modemID {
            await detail.session.refreshModem(sourceID)
        }
    }

    private func loadLocalProfiles(source: TransferSource, imei: String) async throws -> [TransferProfile] {
        let current = revision
        if remoteCard?.closed == true { closeRemoteCard() }
        do {
            return try await detail.session.protectedRequest { api, token in
                try await BackgroundExecution.run(name: "Read local SIM") {
                    try await self.localProfiles(api: api, token: token, source: source, imei: imei, revision: current)
                }
            }
        } catch {
            if current == revision { closeRemoteCard() }
            throw error
        }
    }

    private func localProfiles(api: BackendAPI, token: String?, source: TransferSource, imei: String, revision: Int) async throws -> [TransferProfile] {
        guard api.address.scheme == "https" else { throw BackendFailure.local("detail.localReaderHTTPS") }
        if remoteCard == nil {
            let connection = try await api.socket(["modems", detail.modemID, "esim-transfers", "sessions"], token: token)
            guard self.revision == revision, self.source == source, !Task.isCancelled else {
                connection.close()
                throw CancellationError()
            }
            let remote = RemoteAPDUSession(socket: connection, source: source)
            remoteCard = remote
            try await remote.connect(access: smartCards) { [weak self, weak remote] in
                guard let self, remoteCard === remote else { return }
                selection.clearProfiles()
                failure = .local("detail.remoteCardInterrupted")
            }
        }
        guard let remoteCard, !remoteCard.closed else { throw BackendFailure.local("detail.remoteCardInterrupted") }
        return try await remoteCard.profiles(imei: imei)
    }

    private func closeRemoteCard() {
        remoteCard?.close()
        remoteCard = nil
    }

    private func refreshLocalReaders() {
        selection.sources.removeAll { $0.type == "client_ccid" }
        selection.sources += smartCards.readers().map {
            TransferSource(type: "client_ccid", id: $0.name, name: $0.name,
                           detail: detailText($0.cardPresent ? "detail.localReader" : "detail.localReaderInsertCard"),
                           requiresSourceImei: true, cardPresent: $0.cardPresent)
        }
    }

    private func report(_ error: Error, current: Int) {
        if revision == current, !Task.isCancelled, !cancelling { failure = .wrapping(error) }
    }
}
