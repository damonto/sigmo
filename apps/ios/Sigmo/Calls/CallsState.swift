import AVFAudio
import Foundation
import Intents
import Observation

@MainActor @Observable
final class CallsState {
    static let legacyAudioActivityType = CallCallbackRouter.legacyAudioActivityType
    private let callbacks: CallCallbackRouter
    private let monitor = CallMonitor()
    private let media: CallMediaSession
    var systemCallback: SystemCallbackRequest? { callbacks.systemCallback }
    var audio: CallAudio { media.audio }

    private(set) var calls: [UUID: ActiveCall] = [:] {
        didSet { updatePlaybackAvailability() }
    }
    private(set) var revision = 0
    var presented = false
    var foreground = true {
        didSet { updatePlaybackAvailability() }
    }
    private var systemAudioActive = false
    var failure: BackendFailure? {
        didSet {
            if let failure, failure != oldValue {
                AppDiagnostics.record(failure, category: "calls", operation: "call.failed")
            }
        }
    }
    var callbackNumber: String?
    let contacts: CallContacts
    let recordings: CallRecordings
    private(set) var clientID: String
    let store: BackendStore
    let system: CallSystemBridge
    @ObservationIgnored private let diagnostics: CallDiagnostics
    @ObservationIgnored private let fixtures: Bool
    private let demo: Bool
    private(set) var demoStopped = false
    @ObservationIgnored private let identity: PushPersistence
    @ObservationIgnored private var bootstraps: [UUID: Task<Void, Never>] = [:]
    @ObservationIgnored private var access: [UUID: Int] = [:]
    @ObservationIgnored private var ended: [CallIdentity: Date] = [:]
    @ObservationIgnored private var endedUUIDs: [UUID: Date] = [:]
    @ObservationIgnored private var reporting: Set<UUID> = [] {
        didSet { updatePlaybackAvailability() }
    }

    init(store: BackendStore, fixtures: Bool = false, demo: Bool = false, clientID: String? = nil, recordings: CallRecordings? = nil,
         identity: PushPersistence = .keychain, contacts: CallContacts = CallContacts(), diagnostics: DiagnosticLogStore = AppDiagnostics.store,
         system: CallSystemBridge? = nil) {
        self.demo = demo
        self.contacts = contacts
        self.store = store
        self.fixtures = fixtures || demo
        self.identity = identity
        self.diagnostics = CallDiagnostics(store: diagnostics)
        self.system = system ?? CallSystemBridge(enabled: !fixtures && !demo, diagnostics: diagnostics)
        self.recordings = recordings ?? CallRecordings(directory: (fixtures || demo) ? URL.temporaryDirectory.appending(path: "SigmoCalls-\(UUID())") : nil)
        self.clientID = clientID ?? (demo ? "demo-\(UUID().uuidString)" : fixtures ? "fixture-call-client" : "")
        self.callbacks = CallCallbackRouter(directory: self.recordings.directory)
        self.media = CallMediaSession(diagnostics: self.diagnostics, fixtures: fixtures || demo)
        restoreClientIdentity()
        self.system.perform = { [weak self] action in
            guard let self else { throw CancellationError() }
            try await self.perform(action)
        }
        self.system.reset = { [weak self] in self?.reset() }
        self.system.audioActivated = { [weak self] active in
            self?.systemAudioActive = active
            if !active { self?.audio.recordingInterrupted() }
            self?.updatePlaybackAvailability()
        }
        audio.onFailure = { [weak self] error in
            guard let self else { return }
            self.media.mediaFailed(error, in: self)
        }
    }

    var primary: ActiveCall? {
        calls.values.first { $0.ownsCall && !$0.endRequested }
            ?? calls.values.first { !$0.endRequested }
    }

    private func restoreClientIdentity() {
        guard clientID.isEmpty else { return }
        do {
            if let data = try identity.read("call-client", false) {
                guard let value = String(data: data, encoding: .utf8),
                      value.range(of: "^[A-Za-z0-9_-]{1,128}$", options: .regularExpression) != nil else {
                    throw BackendFailure.local("push.keychainUnavailable")
                }
                clientID = value
            } else {
                let value = UUID().uuidString
                try identity.write("call-client", Data(value.utf8), false)
                clientID = value
            }
            if failure?.code == "push.keychainUnavailable" { failure = nil }
        } catch { failure = .local("push.keychainUnavailable") }
    }
    var incoming: ActiveCall? { calls.values.first { $0.record?.incoming == true && !$0.answering && !$0.endRequested } }
    var hasCall: Bool { !calls.isEmpty }

    private func updatePlaybackAvailability() {
        recordings.playback.allowed = foreground && !hasCall && reporting.isEmpty && !systemAudioActive
    }

    func name(_ call: ActiveCall) -> String {
        name(number: call.number, session: store.sessions[call.line.backendID], region: call.line.region)
    }

    func name(number: String, session: BackendSession?, region: String? = nil) -> String {
        let matches = session?.contacts(matching: number) ?? []
        if matches.count == 1 { return matches[0].displayName }
        if matches.isEmpty, let name = contacts.name(for: number, region: region ?? "") { return name }
        return PhoneNumberDisplay.format(number, regionCode: region)
    }

    func available(_ line: CallLine) -> Bool {
        !line.profileID.isEmpty && (try? session(for: line)) != nil && !clientID.isEmpty
    }

    var availableLines: [CallLine] {
        store.sessions.values.flatMap { session in session.modems.map { CallLine(session: session, modem: $0) } }
            .filter { available($0) }.sorted { ($0.backendName, $0.label, $0.id) < ($1.backendName, $1.label, $1.id) }
    }

    @discardableResult
    func requestCallback(_ activity: NSUserActivity) -> Bool { callbacks.requestCallback(activity, in: self) }

    @discardableResult
    func requestCallback(_ intent: INIntent) -> Bool { callbacks.requestCallback(intent, in: self) }

    func callbackLine(for number: String) -> CallLine? { callbacks.callbackLine(for: number, in: self) }

    func resolveSystemCallback(_ request: SystemCallbackRequest) async -> SystemCallbackDestination {
        await callbacks.resolveSystemCallback(request, in: self)
    }

    func consumeSystemCallback(_ request: SystemCallbackRequest) { callbacks.consumeSystemCallback(request) }

    func rememberCallbackRoute(number: String, line: CallLine, startedAt: String) {
        do { try callbacks.rememberCallbackRoute(number: number, line: line, startedAt: startedAt) }
        catch { failure = .local("calls.callbackRouteNotSaved") }
    }

    func session(for line: CallLine) throws -> BackendSession {
        guard let session = store.sessions[line.backendID], session.canAccessDevices,
              session.configuration.address.absoluteString == line.address,
              let modem = session.modems.first(where: { $0.id == line.modemID }), modem.sim.identifier == line.profileID else {
            throw BackendFailure.local("calls.lineUnavailable")
        }
        return session
    }

    func dial(number: String, line: CallLine) async {
        restoreClientIdentity()
        guard available(line), calls.values.allSatisfy(\.endRequested), CallDigits.callable(number), !CallDigits.isService(number) else {
            failure = .local(hasCall ? "calls.alreadyCalling" : "calls.lineUnavailable")
            return
        }
        if !fixtures, AVAudioApplication.shared.recordPermission == .undetermined { _ = await AVAudioApplication.requestRecordPermission() }
        // The permission sheet can outlive a login, SIM change, or another call.
        guard available(line), calls.values.allSatisfy(\.endRequested) else {
            failure = .local(hasCall ? "calls.alreadyCalling" : "calls.lineUnavailable")
            return
        }
        // The entered prefix determines international dialing; SIM region is only display metadata.
        let normalized = CallDigits.normalize(number)
        let id = UUID()
        calls[id] = ActiveCall(id: id, line: line, number: normalized, ownsCall: true)
        access[id] = store.sessions[line.backendID]?.accessRevision
        recordings.stopPlayback()
        presented = true
        failure = nil
        do { try await system.request(.start(id, normalized)) }
        catch { finish(id, reason: .failed, cause: "start_request_failed"); failure = .wrapping(error) }
    }

    func answer(_ id: UUID, endCurrent: Bool = false) async {
        if !fixtures, foreground, AVAudioApplication.shared.recordPermission == .undetermined { _ = await AVAudioApplication.requestRecordPermission() }
        do {
            if endCurrent, let current = calls.values.first(where: { $0.ownsCall && $0.id != id && !$0.endRequested }) {
                try await system.request([.end(current.id), .answer(id)])
                return
            }
            try await system.request(.answer(id))
        } catch { failure = .wrapping(error) }
    }

    func act(_ action: CallAction) async {
        do { try await system.request(action) }
        catch { failure = .wrapping(error) }
    }

    func toggleRecording() async {
        guard !demoStopped else { return }
        if recordings.activeID != nil { await recordings.stop(audio: audio)?.value }
        else {
            guard let id = primary?.id else { return }
            await recordings.load()
            guard !Task.isCancelled, !demoStopped, let call = primary, call.id == id, recordings.activeID == nil else { return }
            recordings.start(call: call, audio: audio)
            if demo, recordings.activeCallID == call.id { audio.emitDemoRecording() }
            #if DEBUG
            if fixtures && !demo, recordings.activeCallID == call.id { CallsFixture.emitRecordingAudio(to: audio) }
            #endif
        }
    }

    private func perform(_ action: CallAction) async throws {
        diagnostics.record("call.action.started", id: action.id,
                           fields: ["action": action.diagnosticName, "waitingForBootstrap": String(bootstraps[action.id] != nil)])
        await bootstraps[action.id]?.value
        switch action {
        case .start, .answer:
            // Release playback before configuring/fulfilling the system action.
            // A delayed deactivation must never tear down the new call session.
            await recordings.playback.stop()?.value
            try Task.checkCancellation()
        default: break
        }
        guard let call = calls[action.id] else {
            if case .end = action, endedUUIDs[action.id] != nil { return }
            diagnostics.record("call.action.unavailable", id: action.id,
                               fields: ["action": action.diagnosticName, "alreadyEnded": String(endedUUIDs[action.id] != nil)])
            throw BackendFailure.local("calls.ended")
        }
        do {
            let session = try session(for: call.line)
            guard access[call.id] == session.accessRevision else { throw BackendFailure.local("calls.lineUnavailable") }
            failure = nil
            switch action {
            case .start:
                if !fixtures { try audio.prepare() }
                system.connecting(call.id)
                // Restoring media for this installation never places another carrier call.
                if let record = call.record {
                    if record.connected { system.connected(call.id, at: BackendTimestamp.parse(record.answeredAt)) }
                    media.startMedia(call.id, in: self)
                    return
                }
                let submission = CallDial(to: call.number, clientId: clientID, expectedProfileId: call.line.profileID)
                let record: CallRecord
                do {
                    record = try await session.callRequest { api, token in try await api.dial(modemID: call.line.modemID, submission: submission, token: token) }
                } catch {
                    // The response can be lost after the backend accepted the dial.
                    let snapshot = try? await session.callRequest { api, token in try await api.calls(modemID: call.line.modemID, token: token) }
                    guard let accepted = snapshot?.first(where: { !$0.terminal && $0.ownerClientId == self.clientID && $0.number == call.number }) else {
                        failure = .local("calls.dialUnconfirmed")
                        throw error
                    }
                    record = accepted
                }
                guard calls[call.id] != nil else { return }
                ingest(record, line: call.line, id: call.id)
            case .answer:
                guard !calls.values.contains(where: { $0.id != call.id && $0.ownsCall && !$0.endRequested }) else { throw BackendFailure.local("calls.alreadyCalling") }
                guard call.record?.incoming == true else { throw BackendFailure.local("calls.ended") }
                if !fixtures { try audio.prepare() }
                calls[call.id]?.answering = true
                let result = try await update(call, CallUpdate(clientId: clientID, state: "active"))
                calls[call.id]?.answering = false
                ingest(result, line: call.line, id: call.id)
                if foreground, calls[call.id]?.ownsCall == true { presented = true }
            case .end:
                calls[call.id]?.endRequested = true
                if call.record != nil {
                    do { _ = try await update(call, CallUpdate(clientId: clientID, state: "ended", reason: call.record?.incoming == true ? "busy" : nil)) }
                    catch {
                        if (error as? BackendFailure)?.code == "call_in_use" { finish(call.id, reason: .answeredElsewhere, cause: "other_owner"); return }
                        calls[call.id]?.endRequested = false
                        throw BackendFailure.local("calls.endUnconfirmed")
                    }
                }
                finish(call.id, reason: .remoteEnded, report: false, cause: "end_action")
            case .hold(_, let held):
                guard call.ownsCall else { throw BackendFailure.local("calls.ended") }
                let result = try await update(call, CallUpdate(clientId: clientID, hold: held ? "local" : "none"))
                ingest(result, line: call.line, id: call.id)
            case .mute(_, let muted):
                calls[call.id]?.muted = muted
                media.updateAudioInput(in: self)
            case .digits(_, let digits):
                guard let record = call.record, record.canSendDTMF, call.ownsCall else { throw BackendFailure.local("calls.dtmfUnavailable") }
                let clientID = clientID
                try await session.callRequest { api, token in
                    try await api.callDTMF(modemID: call.line.modemID, id: record.id, clientID: clientID, digits: digits, token: token)
                }
            }
        } catch {
            diagnostics.record("call.action.failed", id: action.id, fields: ["action": action.diagnosticName], error: error)
            if Task.isCancelled {
                switch action {
                case .hold, .digits, .mute: throw CancellationError()
                default: break
                }
            }
            calls[call.id]?.answering = false
            calls[call.id]?.failure = .wrapping(error)
            if case .answer = action { finish(call.id, reason: (error as? BackendFailure)?.code == "call_in_use" ? .answeredElsewhere : .failed, cause: "answer_failed") }
            if case .start = action { finish(call.id, reason: .failed, cause: "start_failed") }
            failure = failure ?? .wrapping(error)
            throw error
        }
    }

    private func update(_ call: ActiveCall, _ change: CallUpdate) async throws -> CallRecord {
        let session = try session(for: call.line)
        guard let id = call.record?.id else { throw BackendFailure.local("calls.ended") }
        diagnostics.record("call.update.started", id: call.id,
                           fields: ["backendID": call.line.backendID.uuidString, "operation": change.state == "active" ? "answer" : change.state == "ended" ? "end" : "hold"])
        do {
            let record = try await session.callRequest { api, token in try await api.updateCall(modemID: call.line.modemID, id: id, update: change, token: token) }
            diagnostics.record("call.update.completed", id: call.id, fields: CallDiagnostics.snapshot(record, clientID: clientID))
            return record
        } catch {
            diagnostics.record("call.update.failed", id: call.id, error: error)
            let failure = BackendFailure.wrapping(error)
            guard failure.isNetwork || (failure.status ?? 0) >= 500 || failure.status == 408 else { throw error }
            // A dropped response is not permission to replay a carrier action.
            guard let latest = try? await session.callRequest({ api, token in try await api.call(modemID: call.line.modemID, id: id, token: token) }) else { throw error }
            diagnostics.record("call.update.reconciled", id: call.id, fields: CallDiagnostics.snapshot(latest, clientID: clientID))
            if change.state == "ended", latest.terminal { return latest }
            if latest.ownerClientId == clientID {
                if change.state == "active", latest.connected { return latest }
                if let hold = change.hold, latest.connected,
                   (hold == "local" && latest.localHold) || (hold == "none" && !latest.localHold) { return latest }
            }
            throw error
        }
    }

    @discardableResult
    func ingest(_ record: CallRecord, line: CallLine, id suppliedID: UUID? = nil, source: String = #function) -> Bool {
        guard !demoStopped, record.belongs(to: line), available(line),
              record.backendId?.isEmpty == false, let recordID = record.uuid else { return false }
        let key = CallIdentity(record, line: line)
        guard ended[key] == nil, endedUUIDs[recordID] == nil else { return false }
        let existing = calls.values.first {
            guard $0.line.matches(line) else { return false }
            if let previous = $0.record { return CallIdentity(previous, line: $0.line) == key }
            // The WebSocket can deliver the accepted dial before its HTTP response.
            return $0.ownsCall && record.ownerClientId == clientID && $0.number == record.number
        }
        let id = suppliedID ?? existing?.id ?? recordID
        guard endedUUIDs[id] == nil else { return false }
        if let current = calls[id] {
            guard current.line.matches(line), access[id] == store.sessions[line.backendID]?.accessRevision else { return false }
        }
        switch CallStateTransition.decide(record, replacing: calls[id]?.record, line: line) {
        case .reject: return false
        case .duplicate: return true
        case .apply: break
        }
        if calls[id] == nil, !record.terminal {
            guard bootstraps[id] == nil, record.incoming || record.ownerClientId == clientID else { return false }
            if record.incoming, Date().timeIntervalSince(record.date) >= 90 { return false }
        }
        var snapshot = CallDiagnostics.snapshot(record, clientID: clientID)
        snapshot["backendID"] = line.backendID.uuidString
        snapshot["source"] = source
        snapshot["previousState"] = calls[id]?.record.map { CallDiagnostics.snapshot($0, clientID: clientID)["state"] ?? "other" } ?? "none"
        diagnostics.record("call.state.changed", id: id, fields: snapshot)
        if record.ownerClientId?.isEmpty == false && record.ownerClientId != clientID {
            finish(id, reason: .answeredElsewhere, cause: "other_owner")
            return true
        }
        revision += 1
        if record.terminal {
            if record.state == "failed", calls[id] != nil {
                failure = BackendFailure(code: "call_failed", message: record.reason.isEmpty ? record.stateLabel : record.reasonLabel)
            }
            ended[key] = .now
            finish(id, reason: record.state == "failed" ? .failed : .remoteEnded, cause: "backend_terminal")
            return true
        }
        if record.incoming || record.ownerClientId == clientID {
            rememberCallbackRoute(number: record.number, line: line, startedAt: record.startedAt)
        }
        if calls[id] == nil {
            if record.incoming {
                calls[id] = ActiveCall(id: id, line: line, record: record, number: record.number, ownsCall: false)
                access[id] = store.sessions[line.backendID]?.accessRevision
                reportIncoming(id)
            } else if record.ownerClientId == clientID {
                calls[id] = ActiveCall(id: id, line: line, record: record, number: record.number, ownsCall: true)
                access[id] = store.sessions[line.backendID]?.accessRevision
                Task { [weak self] in
                    guard let self else { return }
                    do { try await self.system.request(.start(id, record.number)) }
                    catch { self.finish(id, reason: .failed, cause: "restore_request_failed"); self.failure = .wrapping(error) }
                }
            }
            return true
        }
        calls[id]?.record = record
        if !record.incoming, record.ownerClientId != clientID {
            finish(id, reason: .answeredElsewhere, cause: "not_incoming_or_other_owner")
            return true
        }
        if record.ownerClientId == clientID { calls[id]?.ownsCall = true }
        if record.connected, existing?.record?.connected != true, record.direction == "outgoing" {
            system.connected(id, at: BackendTimestamp.parse(record.answeredAt))
        }
        if record.hasMedia, calls[id]?.ownsCall == true { media.startMedia(id, in: self) }
        media.updateAudioInput(in: self)
        updateSystemLabels()
        return true
    }

    private func reportIncoming(_ id: UUID) {
        guard let call = calls[id] else { return }
        guard reporting.insert(id).inserted else { return }
        updateSystemLabels()
        system.incoming(id: id, number: call.number, name: name(call)) { [weak self] accepted in
            Task { @MainActor in
                self?.reporting.remove(id)
                if !accepted { self?.finish(id, reason: .unanswered, report: false, cause: "incoming_report_rejected") }
            }
        }
    }

    @discardableResult
    func receivePush(content: PushContent?, id: UUID, connection: BackendConfiguration?, completion: @escaping @Sendable () -> Void) -> Task<Void, Never>? {
        let duplicate = calls[id] != nil || reporting.contains(id) || bootstraps[id] != nil
        let invitation = CallInvitationHandler(id: id, content: content, connection: connection, diagnostics: diagnostics)
        if !duplicate { reporting.insert(id) }
        let result = invitation.report(to: system, duplicate: duplicate, ended: endedUUIDs[id] != nil, completion: completion)
        let diagnostics = diagnostics
        let started = invitation.started
        guard !duplicate else { return nil }
        // Install the task before returning to PushKit. A system answer delivered
        // immediately afterward waits for this snapshot, never for audio activation.
        bootstraps[id] = Task { [weak self] in
            guard let self else { return }
            defer { self.bootstraps[id] = nil; self.reporting.remove(id) }
            var accepted = false
            for await value in result.stream { accepted = value }
            guard accepted else { return }
            guard result.valid, let content, let connection else { self.endInvitation(id, reason: .failed, cause: "invalid_push"); return }
            var phase = "restore_identity"
            do {
                self.restoreClientIdentity()
                let (line, record, revision) = try await invitation.resolve(
                    content: content, connection: connection, in: self, phase: &phase
                )
                guard self.endedUUIDs[id] == nil else { self.endInvitation(id, reason: .remoteEnded, cause: "already_ended"); return }
                if record.terminal { self.endInvitation(id, reason: record.state == "failed" ? .failed : .remoteEnded, cause: "backend_terminal"); return }
                if !record.incoming || (record.ownerClientId?.isEmpty == false && record.ownerClientId != self.clientID) {
                    self.endInvitation(id, reason: .answeredElsewhere, cause: "not_incoming_or_other_owner")
                    return
                }
                guard (content.expiresAt ?? 0) > Int64(Date().timeIntervalSince1970) else {
                    self.endInvitation(id, reason: .unanswered, cause: "push_expired")
                    return
                }
                self.calls[id] = ActiveCall(id: id, line: line, record: record, number: record.number, ownsCall: false)
                self.access[id] = revision
                self.rememberCallbackRoute(number: record.number, line: line, startedAt: record.startedAt)
                self.updateSystemLabels()
                self.monitor.reconcile(in: self)
                diagnostics.record("voip.processed", id: id, category: "push",
                                   fields: ["backendID": connection.id.uuidString, "durationMS": CallDiagnostics.durationMS(since: started)])
                Task { [weak self] in await self?.reloadContacts() }
            } catch {
                diagnostics.record("voip.processing.failed", id: id, category: "push",
                                   fields: ["backendID": connection.id.uuidString, "phase": phase, "durationMS": CallDiagnostics.durationMS(since: started)], error: error)
                guard !Task.isCancelled else { return }
                self.endInvitation(id, reason: .failed, cause: "bootstrap_failed")
                self.failure = .wrapping(error)
            }
        }
        return bootstraps[id]
    }

    private func endInvitation(_ id: UUID, reason: CallEndReason, cause: String, source: String = #function) {
        var fields = CallDiagnostics.ending(reason)
        fields["cause"] = cause
        fields["source"] = source
        diagnostics.record("voip.ended", id: id, category: "push", fields: fields)
        endedUUIDs[id] = .now
        system.ended(id, reason: reason)
    }

    func run() async {
        await monitor.run(in: self)
    }

    func reconcile() async {
        guard !Task.isCancelled, !demoStopped else { return }
        // A PushKit cold launch may precede the first unlock after reboot.
        restoreClientIdentity()
        monitor.reconcile(in: self)
        await reconcileCalls()
        let cutoff = Date().addingTimeInterval(-3600)
        ended = ended.filter { $0.value > cutoff }
        endedUUIDs = endedUUIDs.filter { $0.value > cutoff }
    }

    func reconcile(_ latest: CallRecord, line: CallLine, id: UUID) {
        guard ingest(latest, line: line, id: id), let call = calls[id],
              !call.endRequested, call.record != nil else { return }
        calls[id]?.failure = nil
        if CallStateTransition.timedOut(call, now: .now) {
            finish(id, reason: .unanswered, cause: "incoming_timeout")
        }
    }

    private func reconcileCalls() async {
        for call in Array(calls.values) where !call.endRequested {
            guard bootstraps[call.id] == nil else { continue }
            do {
                let session = try session(for: call.line)
                guard access[call.id] == session.accessRevision else { throw BackendFailure.local("calls.lineUnavailable") }
                guard let record = call.record else { continue }
                let latest = try await session.callRequest { api, token in try await api.call(modemID: call.line.modemID, id: record.id, token: token) }
                guard calls[call.id] != nil else { continue }
                reconcile(latest, line: call.line, id: call.id)
            } catch {
                guard !Task.isCancelled else { return }
                let failure = BackendFailure.wrapping(error)
                let session = try? session(for: call.line)
                let accessChanged = session == nil || access[call.id] != session?.accessRevision
                let missing = failure.source == .backend && failure.status == 404 && failure.code == "call_not_found"
                guard accessChanged || calls[call.id]?.record == call.record else { continue }
                if accessChanged || missing { finish(call.id, reason: .failed, cause: accessChanged ? "access_changed" : "call_not_found") }
                else {
                    // A failed observation does not prove that the carrier call ended.
                    // Keep media and identity so the next event/read can recover it.
                    calls[call.id]?.failure = failure
                }
            }
        }
    }

    func mediaTakenOver(_ id: UUID) {
        finish(id, reason: .answeredElsewhere, cause: "media_other_owner")
    }

    private func updateSystemLabels() {
        for call in calls.values {
            system.update(id: call.id, number: call.number, name: name(call), holding: incoming == nil || incoming?.id == call.id)
        }
    }

    func reloadContacts() async {
        await contacts.reload()
        for session in store.onlineSessions {
            do { try await session.refreshContacts() }
            catch { /* Keep local names as a fallback while an address book is unavailable. */ }
        }
        updateSystemLabels()
    }

    private func finish(_ id: UUID, reason: CallEndReason, report: Bool = true, cause: String, source: String = #function) {
        guard let call = calls.removeValue(forKey: id) else {
            if bootstraps[id] != nil || reporting.contains(id) { endInvitation(id, reason: reason, cause: cause, source: source) }
            return
        }
        // Keep the final state and timestamps within the log store's 16-field
        // limit. Routing/hold details are already in the state-change events.
        var fields = call.record.map { CallDiagnostics.snapshot($0, clientID: clientID).filter { !["direction", "route", "hold"].contains($0.key) } } ?? [:]
        fields.merge(CallDiagnostics.ending(reason)) { _, new in new }
        fields["backendID"] = call.line.backendID.uuidString
        fields["cause"] = cause
        fields["source"] = source
        fields["reportToSystem"] = String(report)
        diagnostics.record("call.finished", id: id, fields: fields)
        endedUUIDs[id] = .now
        if let uuid = call.record?.uuid { endedUUIDs[uuid] = .now }
        if let record = call.record { ended[CallIdentity(record, line: call.line)] = .now }
        if recordings.activeCallID == id { recordings.stop(audio: audio) }
        if media.mediaID == id { media.stopMedia() }
        access[id] = nil
        revision += 1
        if report { system.ended(id, reason: reason) }
        if calls.isEmpty { presented = false; media.resetAttempts() }
        updateSystemLabels()
    }

    func stopDemo() async {
        guard demo else { return }
        demoStopped = true
        let tasks = monitor.stop() + Array(bootstraps.values)
        for task in tasks { task.cancel() }
        bootstraps.removeAll()
        for task in tasks { await task.value }
        await recordings.load()
        await recordings.stop(audio: audio)?.value
        await recordings.playback.stop()?.value
        media.stopMedia()
        calls.removeAll()
        presented = false
    }

    private func reset() {
        // Invitations are system calls even before their backend snapshot arrives.
        // Tombstone them before cancelling so a late result cannot recreate one.
        for id in Set(bootstraps.keys).union(reporting) { endedUUIDs[id] = .now }
        for task in bootstraps.values { task.cancel() }
        bootstraps.removeAll()
        reporting.removeAll()
        systemAudioActive = false
        for call in Array(calls.values) {
            let revision = access[call.id]
            finish(call.id, reason: .failed, report: false, cause: "provider_reset")
            Task { [weak self] in
                guard let self, let session = try? self.session(for: call.line), session.accessRevision == revision else { return }
                do { _ = try await self.update(call, CallUpdate(clientId: self.clientID, state: "ended")) }
                catch {
                    if (error as? BackendFailure)?.code != "call_in_use" { self.failure = .local("calls.endUnconfirmed") }
                }
            }
        }
        media.stopMedia()
        updatePlaybackAvailability()
    }
}
