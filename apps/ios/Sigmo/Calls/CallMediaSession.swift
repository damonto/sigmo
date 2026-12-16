import Foundation

@MainActor final class CallMediaSession {
    let audio = CallAudio()
    private let diagnostics: CallDiagnostics
    private let fixtures: Bool
    private var mediaTask: Task<Void, Never>?
    private(set) var mediaID: UUID?
    private var mediaAttempts = 0

    init(diagnostics: CallDiagnostics, fixtures: Bool) {
        self.diagnostics = diagnostics
        self.fixtures = fixtures
        audio.onReady = { [weak self] in
            diagnostics.record("call.media.ready", id: self?.mediaID)
            self?.resetAttempts()
        }
    }

    func resetAttempts() { mediaAttempts = 0 }

    func startMedia(_ id: UUID, in state: CallsState) {
        guard mediaID != id, let call = state.calls[id], !call.endRequested, let record = call.record, record.hasMedia else { return }
        stopMedia()
        mediaID = id
        diagnostics.record("call.media.started", id: id, fields: ["attempt": String(mediaAttempts + 1)])
        if fixtures {
            audio.startLocal()
            updateAudioInput(in: state)
            return
        }
        mediaTask = Task { [weak self, weak state] in
            guard let self, let state else { return }
            do {
                let session = try state.session(for: call.line)
                let ice = try await session.callRequest { api, token in try await api.callICE(token: token) }
                let socket = try await session.callRequest { api, token in try await api.socket(["modems", call.line.modemID, "calls", record.id, "webrtc", "sessions"], token: token) }
                guard self.mediaID == id, !Task.isCancelled else { socket.close(); return }
                self.updateAudioInput(in: state)
                try await self.audio.start(socket: socket, ice: ice, clientID: state.clientID)
                self.updateAudioInput(in: state)
            } catch { if !Task.isCancelled, self.mediaID == id { self.mediaFailed(.wrapping(error), in: state) } }
        }
    }

    func mediaFailed(_ error: BackendFailure, in state: CallsState) {
        guard let id = mediaID else { return }
        diagnostics.record("call.media.failed", id: id, fields: ["attempt": String(mediaAttempts + 1)], error: error)
        stopMedia()
        mediaAttempts += 1
        if error.code == "call_in_use" { state.mediaTakenOver(id); return }
        guard mediaAttempts <= 2 else { state.failure = error; Task { [weak state] in await state?.act(.end(id)) }; return }
        mediaTask = Task { [weak self, weak state] in
            do { try await Task.sleep(for: .seconds(1)) } catch { return }
            if let state { self?.startMedia(id, in: state) }
        }
    }

    func updateAudioInput(in state: CallsState) {
        guard let id = mediaID, let call = state.calls[id] else { return }
        audio.setPaused(call.record?.localHold == true)
        audio.setInput(enabled: !call.muted && call.record?.localHold != true && call.record?.remoteHold != true)
    }

    func stopMedia() {
        if let id = mediaID { diagnostics.record("call.media.stopped", id: id) }
        mediaTask?.cancel(); mediaTask = nil; mediaID = nil; audio.stop()
    }
}
