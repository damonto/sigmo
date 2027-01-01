import Foundation
import Observation

@MainActor @Observable
final class ESIMFlowSession {
    private(set) var runID: UUID?
    @ObservationIgnored private(set) var socket: BackendSocket?
    @ObservationIgnored private var operation: Task<Void, Error>?
    @ObservationIgnored private var started: UUID?

    func prepare() {
        interrupt()
        runID = UUID()
    }

    // A SwiftUI task can reappear with the same identity. Never replay a start.
    func claim(_ id: UUID) -> Bool {
        guard runID == id, started != id else { return false }
        started = id
        return true
    }

    func run(_ runID: UUID, session: BackendSession, generation: Int, modemID id: String, path: [String], data: Data,
             local: RemoteAPDUSession?, willSendStart: @escaping @MainActor () throws -> Void,
             consume: @escaping @MainActor (ESIMServerMessage) throws -> Bool) async throws {
        let operation = Task {
            try session.check(generation)
            await session.invalidateModemReads(id)
            try session.check(generation)
            try await session.protectedRequest { api, token in
                try await BackgroundExecution.run(name: "eSIM operation") {
                    let connection: BackendSocket
                    if let local { connection = local.socket }
                    else { connection = try await api.socket(path, token: token) }
                    try await withTaskCancellationHandler {
                        try await self.exchange(connection, start: data, runID: runID, remote: local,
                                                willSendStart: willSendStart, consume: consume)
                    } onCancel: { connection.close() }
                }
            }
        }
        self.operation = operation
        defer { if self.runID == runID { self.operation = nil } }
        try await withTaskCancellationHandler {
            try await operation.value
        } onCancel: { operation.cancel() }
    }

    private func exchange(_ connection: BackendSocket, start: Data, runID: UUID, remote: RemoteAPDUSession?,
                          willSendStart: @MainActor () throws -> Void, consume: @MainActor (ESIMServerMessage) throws -> Bool) async throws {
        guard self.runID == runID, !Task.isCancelled else { connection.close(); throw CancellationError() }
        socket = connection
        defer { connection.close(); remote?.close(); if self.runID == runID { socket = nil } }
        // A send can reach the service even if the local wait is interrupted.
        try willSendStart()
        try await connection.send(start)
        while !Task.isCancelled, self.runID == runID {
            let event: ESIMServerMessage
            if let remote { event = try await remote.receive() }
            else { event = try JSONDecoder().decode(ESIMServerMessage.self, from: await connection.receive()) }
            try Task.checkCancellation()
            guard self.runID == runID else { throw CancellationError() }
            if try consume(event) { return }
        }
        throw CancellationError()
    }

    func cancel(rejectPreview: Bool, gracePeriod: Duration) async {
        let operation = operation
        if let socket {
            // Bound both sending the request and waiting for server cleanup.
            let timeout = Task {
                try await Task.sleep(for: gracePeriod)
                socket.close()
            }
            defer {
                timeout.cancel()
                socket.close()
            }
            do {
                try await withTaskCancellationHandler {
                    try Task.checkCancellation()
                    let message = rejectPreview ? ESIMClientMessage(type: .confirm, accept: false) : ESIMClientMessage(type: .cancel)
                    try await socket.send(JSONEncoder().encode(message))
                    if rejectPreview, let operation {
                        // Keep the transport alive while the server cancels the eUICC and SM-DP+ session.
                        _ = await operation.result
                    }
                } onCancel: { socket.close() }
            } catch {
                // Closing also cancels the server session when delivery is impossible.
            }
        }
    }

    func interrupt() {
        operation?.cancel()
        operation = nil
        socket?.close()
        socket = nil
        runID = nil
    }
}
