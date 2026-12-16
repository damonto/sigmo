import Foundation

@MainActor final class CallMonitor {
    private struct MonitorKey: Hashable {
        let line: String
        let address: String
        let session: ObjectIdentifier
        let access: Int
    }
    private struct Monitor {
        let id: UUID
        let task: Task<Void, Never>
    }
    private var monitors: [MonitorKey: Monitor] = [:]

    @discardableResult
    func stop() -> [Task<Void, Never>] {
        let tasks = monitors.values.map(\.task)
        monitors.removeAll()
        for task in tasks { task.cancel() }
        return tasks
    }

    func run(in state: CallsState) async {
        defer { stop() }
        while !Task.isCancelled, !state.demoStopped {
            await state.reconcile()
            do { try await Task.sleep(for: .seconds(2)) } catch { return }
        }
    }

    func reconcile(in state: CallsState) {
        var wanted: Set<MonitorKey> = []
        for session in state.store.sessions.values where session.canAccessDevices {
            for modem in session.modems {
                let line = CallLine(session: session, modem: modem)
                guard state.foreground || state.calls.values.contains(where: { $0.line.id == line.id }) else { continue }
                let key = MonitorKey(line: line.id, address: line.address,
                                     session: ObjectIdentifier(session), access: session.accessRevision)
                wanted.insert(key)
                if monitors[key] == nil {
                    let id = UUID()
                    let task = Task { [weak self, weak state] in
                        await self?.monitor(line, session: session, isCurrent: { [weak state] in
                            session.accessRevision == key.access && (try? state?.session(for: line)) === session
                        }) { [weak state] record in
                            state?.ingest(record, line: line)
                        }
                        if self?.monitors[key]?.id == id { self?.monitors[key] = nil }
                    }
                    monitors[key] = Monitor(id: id, task: task)
                }
            }
        }
        for key in Array(monitors.keys) where !wanted.contains(key) { monitors.removeValue(forKey: key)?.task.cancel() }
    }

    private func monitor(_ line: CallLine, session: BackendSession, isCurrent: () -> Bool,
                         receive: (CallRecord) -> Void) async {
        var attempt = 0
        while !Task.isCancelled, isCurrent() {
            do {
                let connected = try await session.callRequest { api, token in try await api.socket(["modems", line.modemID, "calls", "events"], token: token) }
                defer { connected.close() }
                guard isCurrent() else { return }
                let snapshot = try await session.callRequest { api, token in try await api.calls(modemID: line.modemID, token: token) }
                try Task.checkCancellation()
                guard isCurrent() else { return }
                for record in snapshot where !record.terminal { receive(record) }
                attempt = 0
                try await withTaskCancellationHandler {
                    while !Task.isCancelled {
                        let event = try JSONDecoder().decode(CallEvent.self, from: await connected.receive())
                        try Task.checkCancellation()
                        guard isCurrent() else { return }
                        if event.type == "call", let call = event.call { receive(call) }
                    }
                } onCancel: { connected.close() }
            } catch { /* The periodic snapshot reconciles dropped events and expired access. */ }
            attempt = min(attempt + 1, 4)
            do { try await Task.sleep(for: .seconds(min(15, 1 << attempt))) } catch { return }
        }
    }
}
