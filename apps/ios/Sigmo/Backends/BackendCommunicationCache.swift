import Foundation
import Observation

@MainActor @Observable
final class BackendCommunicationCache {
    private(set) var savedContacts: [SigmoContact] = [] {
        didSet { contactIndex = ContactIndex(savedContacts) }
    }
    @ObservationIgnored private var contactIndex = ContactIndex([])
    @ObservationIgnored private var contactsRevision = 0
    @ObservationIgnored private var contactsTask: Task<Void, Error>?
    @ObservationIgnored private var contactsLoadedAt = Date.distantPast
    @ObservationIgnored private var linesTask: Task<[CommunicationLine], Error>?
    @ObservationIgnored private var linesRevision = 0
    @ObservationIgnored private var cachedLines: [CommunicationLine] = []
    @ObservationIgnored private var linesLoadedAt = Date.distantPast

    func clearCommunicationCache() {
        clearContactCache()
        invalidateCommunicationLines()
    }

    private func clearContactCache() {
        contactsRevision += 1
        contactsTask?.cancel()
        contactsTask = nil
        contactsLoadedAt = .distantPast
        savedContacts = []
    }

    func invalidateCommunicationLines() {
        linesRevision += 1
        linesTask?.cancel()
        linesTask = nil
        cachedLines = []
        linesLoadedAt = .distantPast
    }

    func refreshContacts(in session: BackendSession, force: Bool) async throws {
        guard session.canAccessDevices else {
            clearContactCache()
            return
        }
        if !force, let task = contactsTask { return try await task.value }
        if !force, session.clock.now().timeIntervalSince(contactsLoadedAt) < 15 { return }
        contactsTask?.cancel()
        contactsRevision += 1
        let request = contactsRevision
        let revision = session.accessRevision
        let task = Task { @MainActor in
            defer { if request == contactsRevision { contactsTask = nil } }
            let result = try await session.protectedRequest { api, token in try await api.contacts(token: token) }
            guard !Task.isCancelled, revision == session.accessRevision, request == contactsRevision,
                  session.canAccessDevices else { throw CancellationError() }
            savedContacts = result
            contactsLoadedAt = session.clock.now()
        }
        contactsTask = task
        try await task.value
    }

    func communicationLines(in session: BackendSession) async throws -> [CommunicationLine] {
        guard session.canAccessDevices else {
            invalidateCommunicationLines()
            throw CancellationError()
        }
        if let task = linesTask { return try await task.value }
        if session.clock.now().timeIntervalSince(linesLoadedAt) < 15 { return cachedLines }
        let revision = session.accessRevision, request = linesRevision
        let task = Task { @MainActor in
            defer { if request == linesRevision { linesTask = nil } }
            let result = try await session.protectedRequest { api, token in try await api.communicationLines(token: token, cached: true) }
            guard !Task.isCancelled, revision == session.accessRevision, request == linesRevision, session.canAccessDevices else { throw CancellationError() }
            cachedLines = result
            linesLoadedAt = session.clock.now()
            return result
        }
        linesTask = task
        return try await task.value
    }

    func contacts(matching number: String) -> [SigmoContact] {
        // Register the observable dependency; the derived index is not observed.
        _ = savedContacts
        return contactIndex.matches(number)
    }

    func contact(for number: String) -> SigmoContact? {
        let matches = contacts(matching: number)
        return matches.count == 1 ? matches[0] : nil
    }
}
