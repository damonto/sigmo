import Foundation

@MainActor
struct CallInvitationHandler {
    let id: UUID
    let content: PushContent?
    let connection: BackendConfiguration?
    let diagnostics: CallDiagnostics
    let started = ContinuousClock.now

    func report(to system: CallSystemBridge, duplicate: Bool, ended: Bool,
                completion: @escaping @Sendable () -> Void) -> (valid: Bool, stream: AsyncStream<Bool>) {
        let issues = CallDiagnostics.validationIssues(content: content, id: id, connection: connection, ended: ended)
        let valid = issues.isEmpty
        var fields = ["valid": String(valid), "duplicate": String(duplicate), "validationIssues": issues.joined(separator: ",")]
        fields["backendID"] = connection?.id.uuidString
        if let expiry = content?.expiresAt { fields["expiresAt"] = String(expiry) }
        diagnostics.record("voip.received", id: id, category: "push", fields: fields)
        // Even an expired or undecryptable VoIP invitation is reported before
        // asynchronous work. Reporting the same UUID makes duplicate delivery safe.
        let result = AsyncStream<Bool>.makeStream(bufferingPolicy: .bufferingNewest(1))
        system.incoming(id: id, number: valid ? content?.sender ?? "" : "", name: nil) { accepted in
            diagnostics.record("voip.reported", id: id, category: "push",
                               fields: ["accepted": String(accepted), "durationMS": CallDiagnostics.durationMS(since: started)])
            completion()
            result.continuation.yield(accepted)
            result.continuation.finish()
        }
        return (valid, result.stream)
    }

    func resolve(content: PushContent, connection: BackendConfiguration, in state: CallsState,
                 phase: inout String) async throws -> (CallLine, CallRecord, Int) {
        diagnostics.record("voip.bootstrap.started", id: id, category: "push", fields: ["backendID": connection.id.uuidString])
        phase = "resolve_session"
        guard let session = state.store.sessions[connection.id], session.configuration.address == connection.address else { throw BackendFailure.local("calls.lineUnavailable") }
        phase = "refresh_session"
        if !session.canAccessDevices || !session.hasLoadedModems { await session.refresh(force: true) }
        let revision = session.accessRevision
        phase = "resolve_line"
        guard let modem = session.modems.first(where: { $0.id == content.modemId && $0.sim.identifier == content.profileId }) else { throw BackendFailure.local("calls.lineUnavailable") }
        let line = CallLine(session: session, modem: modem)
        phase = "fetch_snapshot"
        diagnostics.record("voip.snapshot.started", id: id, category: "push", fields: ["backendID": connection.id.uuidString])
        guard let callID = content.callId else { throw BackendFailure.local("calls.ended") }
        let record = try await session.callRequest { api, token in
            try await api.call(modemID: modem.id, id: callID, token: token)
        }
        var snapshot = CallDiagnostics.snapshot(record, clientID: state.clientID)
        snapshot["backendID"] = connection.id.uuidString
        snapshot["durationMS"] = CallDiagnostics.durationMS(since: started)
        diagnostics.record("voip.snapshot.received", id: id, category: "push", fields: snapshot)
        phase = "validate_snapshot"
        diagnostics.record("voip.snapshot.validated", id: id, category: "push", fields: [
            "backendMatches": String(record.backendId == content.backendId),
            "profileMatches": String(record.profileId == line.profileID),
            "callMatches": String(record.id == callID),
            "modemMatches": String(record.modemId == nil || record.modemId == line.modemID),
            "uuidMatches": String(record.uuid == id)
        ])
        guard record.backendId == content.backendId, record.belongs(to: line),
              record.id == callID, record.uuid == id else { throw BackendFailure.local("calls.ended") }
        try Task.checkCancellation()
        guard session === state.store.sessions[connection.id], session.accessRevision == revision,
              state.available(line) else { throw BackendFailure.local("calls.lineUnavailable") }
        return (line, record, revision)
    }
}
