import Foundation
import Observation

@MainActor @Observable
final class BackendDeviceState {
    private(set) var modems: [Modem] = []
    private(set) var hasLoadedModems = false
    private(set) var lastRefresh: Date?
    private(set) var detailFailures: [String: BackendFailure] = [:]
    private(set) var refreshingDetails: Set<String> = []
    @ObservationIgnored private var detailTasks: [String: Task<ModemRefreshResult, Never>] = [:]
    @ObservationIgnored private var listRevision = 0
    @ObservationIgnored private var detailRevisions: [String: Int] = [:]

    func stop() {
        for task in detailTasks.values { task.cancel() }
        detailTasks.removeAll()
        refreshingDetails.removeAll()
    }

    func clear() {
        listRevision += 1
        modems = []
        hasLoadedModems = false
        lastRefresh = nil
        detailFailures = [:]
    }

    // A superseded list cannot change connection health. Authentication errors
    // still apply to the whole session, even when a device write overtook the list.
    func load(in session: BackendSession, token: String?, generation: Int) async throws -> Bool {
        let revision = listRevision
        let devices: [Modem]
        do {
            devices = try await session.api.modems(token: token)
        } catch {
            guard revision == listRevision || BackendAuthenticationState.requiresLogin(error) else { return false }
            throw error
        }
        try session.check(generation)
        guard revision == listRevision else { return false }
        guard Set(devices.map(\.id)).count == devices.count else { throw BackendFailure.local("api.invalidResponse") }
        modems = devices
        hasLoadedModems = true
        detailFailures = detailFailures.filter { id, _ in devices.contains { $0.id == id } }
        lastRefresh = session.clock.now()
        return true
    }

    // Invalidate reads begun before a write without cancelling other protected operations.
    func invalidateModemReads(_ id: String) async {
        listRevision += 1
        detailRevisions[id, default: 0] += 1
        if let task = detailTasks[id] {
            task.cancel()
            _ = await task.value
        }
    }

    @discardableResult
    func refreshModem(_ id: String, in session: BackendSession) async -> ModemRefreshResult {
        guard !Task.isCancelled, session.canAccessDevices else { return .invalidated }
        if let task = detailTasks[id] { return await task.value }
        let current = session.generation
        let revision = detailRevisions[id, default: 0]
        refreshingDetails.insert(id)
        let task = Task<ModemRefreshResult, Never> { [weak self] in
            guard let self else { return .invalidated }
            defer {
                if current == session.generation {
                    refreshingDetails.remove(id)
                    detailTasks[id] = nil
                }
            }
            do {
                let token = try await session.freshToken()
                let device = try await session.gate.run { try await session.api.modem(id, token: token) }
                try session.check(current)
                guard revision == detailRevisions[id, default: 0] else { return .invalidated }
                guard let index = modems.firstIndex(where: { $0.id == id }) else { return .invalidated }
                guard device.id == id else { throw BackendFailure.local("api.invalidResponse") }
                modems[index] = device
                detailFailures[id] = nil
                return .refreshed
            } catch {
                guard session.isCurrent(current), revision == detailRevisions[id, default: 0] else { return .invalidated }
                if session.handleAuthenticationFailure(error) { return .invalidated }
                let failure = BackendFailure.wrapping(error)
                if failure.status == 404 {
                    modems.removeAll { $0.id == id }
                    session.unread.remove(id)
                }
                detailFailures[id] = failure
                return .failed(failure)
            }
        }
        detailTasks[id] = task
        return await withTaskCancellationHandler { await task.value } onCancel: { task.cancel() }
    }
}

enum ModemRefreshResult: Sendable {
    case refreshed
    case failed(BackendFailure)
    case invalidated
}
