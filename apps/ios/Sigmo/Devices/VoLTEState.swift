import Foundation
import Observation

@MainActor @Observable
final class VoLTEState {
    let scope: ProfileConnectionScope
    private(set) var settings: VoLTESettings?
    private let reads = ConnectionReadState()
    var loading: Bool { reads.loading }
    private(set) var updating = false
    var loadFailure: BackendFailure? { reads.failure }
    private(set) var observedAt = Date()
    var failure: BackendFailure?

    init(detail: ModemDetailState, profileID: String?) {
        scope = ProfileConnectionScope(detail: detail, profileID: profileID, capability: "volte")
    }

    private var busy: Bool { updating || scope.detail.busy }
    var canChange: Bool { scope.radioAvailable && settings?.knownDataPath == true && loadFailure == nil && !busy }
    var canChangeDataPath: Bool { canChange && settings?.enabled == false && settings?.dataPath != "mbim" }

    func load(reconciling: Bool = false, refreshModem: Bool = true) async {
        clearIfUnavailable()
        guard scope.available, !Task.isCancelled, reconciling || (!busy && !reads.inFlight) else { return }
        await loadSnapshot(revision: reads.begin(showLoading: settings == nil), refreshModem: refreshModem)
    }

    func reload(refreshModem: Bool = true) async {
        clearIfUnavailable()
        guard scope.available, !Task.isCancelled, !busy, !reads.inFlight else { return }
        let revision = reads.begin(showLoading: settings == nil)
        await loadSnapshot(revision: revision, refreshModem: refreshModem)
        guard reads.isCurrent(revision), !Task.isCancelled else { return }
        failure = loadFailure
    }

    private func loadSnapshot(revision: Int, refreshModem: Bool) async {
        defer { clearIfUnavailable() }
        let id = scope.modemID
        await reads.perform(revision, in: scope, refreshModem: refreshModem) { api, token in
            try await api.volteSettings(id, token: token)
        } apply: { value in
            settings = value
            observedAt = Date()
        }
    }

    func observePending(interval: Duration = .seconds(2)) async {
        await scope.observeConnection(interval: interval, isPending: {
            guard !self.reads.inFlight, !self.busy,
                  let settings = self.settings, settings.enabled else { return nil }
            return settings.progress?.pending == true || settings.state == "connecting"
        }, refresh: { await self.reload(refreshModem: false) })
    }

    func setEnabled(_ enabled: Bool) async {
        guard canChange, let settings, settings.enabled != enabled else { return }
        await update(.init(enabled: enabled, dataPath: settings.dataPath == "mbim" ? nil : settings.dataPath))
    }

    func selectDataPath(_ path: VoLTEDataPath) async {
        guard canChangeDataPath, settings?.dataPath != path.rawValue else { return }
        await update(.init(enabled: false, dataPath: path.rawValue))
    }

    private func update(_ value: VoLTESubmission) async {
        reads.invalidate()
        updating = true
        failure = nil
        defer { updating = false; clearIfUnavailable() }
        var writeFailure: BackendFailure?
        do {
            let id = scope.modemID
            try await scope.write { api, token in try await api.updateVoLTE(id, settings: value, token: token) }
        } catch {
            guard scope.available, !Task.isCancelled else { return }
            writeFailure = .wrapping(error)
        }
        await load(reconciling: true, refreshModem: writeFailure != nil)
        guard scope.available, !Task.isCancelled else { return }
        failure = writeFailure ?? loadFailure
    }

    private func clearIfUnavailable() {
        guard !scope.available else { return }
        reads.invalidate()
        settings = nil
        failure = nil
    }
}
