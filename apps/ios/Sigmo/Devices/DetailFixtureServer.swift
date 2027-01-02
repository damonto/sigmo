import Foundation
import Synchronization

// In-memory device behavior shared by explicit demo sessions and automated tests.
// These transports never create a URLSession or access physical hardware.
final class DetailFixtureBuffer: Sendable {
    private struct State {
        var queue: [Data] = []
        var waiting: CheckedContinuation<Data, Error>?
        var closed = false
    }
    private let state = Mutex(State())
    func push(_ data: Data) {
        let waiting = state.withLock { state -> CheckedContinuation<Data, Error>? in
            guard !state.closed else { return nil }
            if let waiting = state.waiting { state.waiting = nil; return waiting }
            state.queue.append(data)
            return nil
        }
        waiting?.resume(returning: data)
    }
    func receive() async throws -> Data {
        try Task.checkCancellation()
        return try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { continuation in
                state.withLock { state in
                    if state.closed { continuation.resume(throwing: CancellationError()) }
                    else if !state.queue.isEmpty { continuation.resume(returning: state.queue.removeFirst()) }
                    else { state.waiting = continuation }
                }
            }
        } onCancel: { self.close() }
    }
    func close() {
        let waiting = state.withLock { state -> CheckedContinuation<Data, Error>? in
            state.closed = true
            state.queue = []
            let waiting = state.waiting
            state.waiting = nil
            return waiting
        }
        waiting?.resume(throwing: CancellationError())
    }
}

actor DetailFixtureServer {
    enum Scenario {
        case standard, delayedProfiles, unavailableProfiles, singleHardware, notifications, delayedDiscoveries, noDiscoveries, unavailableDiscoveries, emptyProfiles
        case delayedDeletion, deletionFailure, profileRefresh
        case networkCardBranding
        case delayedActivation, activationFailure
        case mixedTransferProfiles, unsupportedTransferProfiles, peerApprovals
        case delayedSettings, unavailableSettings, unsupportedSettings, settingsWriteFailure
        case delayedSIMPIN, automations
        case connectionSetup, connectionProgress, connectionScan, connectionScanError, connectionEmptyNetworks, connectionReadFailure, connectionWriteFailure, connectionMBIM, connectionUnlicensed, connectionProxyCheck
    }

    private var peerApprovalRound = 0
    private var physical: Bool
    private var locked: Bool
    private let scenario: Scenario
    private let modemNames: [String: String]
    private var slot = 1
    private var number = "+8613800000000"
    private var physicalReminder: SIMReminder?
    private var elements = ["se-a", "se-b"].enumerated().map { index, id in
        SecureElement(id: id, label: "eUICC \(index == 0 ? "A" : "B")", aid: nil, eid: "8904903200000000000000000000000\(index + 1)", freeSpace: index == 0 ? 65_536 : 1_572_864,
                      sasUp: .init(name: "Example accredited site", region: "CN"), certificates: ["GSMA Root CI"])
    }
    private var groups: [ESIMProfileGroup]
    private var communicationLines: [CommunicationLine] = []
    private var notifications: [ESIMNotificationGroup]
    private var activeSE = "se-a"
    private var connections: [String: ConnectionFixture] = [:]
    private var wifiProxy: WiFiProxy?
    private var capabilities = ["wifiCalling", "volte", "esimTransfer"]
    private var pinFixtures: [String: SIMPINFixture] = [:]
    private var modemSettings: [String: ModemSettingsFixture] = [:]
    private var requestStatus: [String: Int] = [:]
    private var profilesOverride: Data?
    private var transferProfilesOverride: [TransferProfile]?
    private var discoveries = [ESIMDiscovery(eventId: "event-1", address: "smdp.example")]
    private(set) var requests: [URLRequest] = []
    private(set) var messages: [Data] = []
    private enum SocketKind {
        case simApplication, download, transfer, sigmoTransfer, peerEvents
    }
    private var sessions: [UUID: (buffer: DetailFixtureBuffer, kind: SocketKind, seID: String)] = [:]
    private var nextProfile = 3
    private var holdSuffix: String?
    private var holdSocketSend = false
    private var previewCancellationResponse: ESIMServerMessage? = .init(type: .completed)
    private var previewRejected = false
    private var previewRejectionWaiter: CheckedContinuation<Void, Never>?
    private var held: CheckedContinuation<Void, Never>?
    private var arrival: CheckedContinuation<Void, Never>?
    var requireConfirmation = true

    init(physical: Bool = false, locked: Bool = false, scenario: Scenario = .standard, number: String = "+8613800000000",
         initialConnection: ConnectionFixture = ConnectionFixture(), modemNames: [String: String] = [:], includesHistory: Bool = false) {
        self.number = number
        self.physical = physical; self.locked = locked
        self.scenario = scenario
        self.modemNames = modemNames
        groups = [
            ESIMProfileGroup(id: "se-a", label: "eUICC A", aid: nil, eid: "89049032000000000000000000000001", profiles: [Self.profile(se: "se-a", iccid: "8986000000000000001", name: "Primary", active: true), Self.profile(se: "se-a", iccid: "8986000000000000002", name: "Travel", active: false)]),
            ESIMProfileGroup(id: "se-b", label: "eUICC B", aid: nil, eid: "89049032000000000000000000000002", profiles: [Self.profile(se: "se-b", iccid: "8986000000000000002", name: "Backup", active: false)])
        ]
        for group in groups.indices {
            for profile in groups[group].profiles.indices where groups[group].profiles[profile].enabled {
                groups[group].profiles[profile].number = number
            }
        }
        notifications = [
            ESIMNotificationGroup(id: "se-a", label: "eUICC A", eid: nil, notifications: [Self.notification(sequence: "18446744073709551615", operation: "install")]),
            ESIMNotificationGroup(id: "se-b", label: "eUICC B", eid: nil, notifications: [])
        ]
        if scenario == .singleHardware {
            groups = Array(groups.prefix(1))
            notifications = Array(notifications.prefix(1))
        } else if scenario == .notifications {
            notifications = [
                ESIMNotificationGroup(id: "se-a", label: "eUICC A", eid: nil, notifications: [
                    Self.notification(sequence: "18446744073709551615", operation: "install"),
                    Self.notification(sequence: "2", operation: "enable"),
                    Self.notification(sequence: "3", operation: "disable"),
                    Self.notification(sequence: "4", operation: "delete")
                ]),
                ESIMNotificationGroup(id: "se-b", label: "eUICC B", eid: nil, notifications: [
                    Self.notification(sequence: "18446744073709551615", operation: "install", seID: "se-b")
                ])
            ]
        }
        if scenario == .noDiscoveries { discoveries = [] }
        if scenario == .unavailableDiscoveries { requestStatus["/esim-discoveries"] = 503 }
        if scenario == .emptyProfiles {
            for index in groups.indices { groups[index].profiles = [] }
        }
        if scenario == .mixedTransferProfiles {
            transferProfilesOverride = [Self.transferProfile("Unsupported line", supported: false), Self.transferProfile("Inactive line", enabled: false)]
        } else if scenario == .unsupportedTransferProfiles {
            transferProfilesOverride = [Self.transferProfile("Unsupported line", supported: false)]
        }
        var connection = initialConnection
        switch scenario {
        case .connectionSetup:
            connection.wifiRequiresSetup = true
            connection.wifi.emergencyAddressUpdateAvailable = true
        case .connectionProgress:
            let now = "2026-11-25T02:30:00Z"
            connection.wifi.enabled = true
            connection.wifi.state = "connecting"
            connection.wifi.progress = .init(attempt: 1, status: "running", stage: "epdg_eap_aka", stageStartedAt: now, retryAt: nil,
                                             steps: [.init(stage: "epdg_ike_init", status: "completed", startedAt: now),
                                                     .init(stage: "epdg_eap_aka", status: "running", startedAt: now)],
                                             lastFailure: nil)
            connection.volte.connected = false
            connection.volte.state = "connecting"
            connection.volte.progress = .init(attempt: 1, status: "waiting", stage: "retry_wait", stageStartedAt: now, retryAt: nil,
                                              steps: [.init(stage: "ims_pdn", status: "failed", startedAt: now),
                                                      .init(stage: "retry_wait", status: "waiting", startedAt: now)],
                                              lastFailure: .init(attempt: 1, stage: "ims_pdn", code: "timeout", at: now))
        case .connectionScan:
            // Keep the busy control visible long enough for UI automation to inspect it.
            connection.scanPolls = 8
        case .connectionScanError: connection.scanOutcome = "failed"
        case .connectionEmptyNetworks: connection.networks = []
        case .connectionReadFailure:
            connection.statuses["GET /internet-connections/current"] = 503
            connection.statuses["GET /network-settings/registration"] = 503
            connection.statuses["GET /wifi-calling/settings"] = 503
            connection.statuses["GET /volte/settings"] = 503
        case .connectionWriteFailure:
            connection.statuses["PUT /internet-connections/current/preferences"] = 503
            connection.statuses["PUT /volte/settings"] = 503
        case .connectionMBIM: connection.volte.dataPath = "mbim"
        case .connectionUnlicensed: capabilities = []
        case .automations:
            capabilities = []
            if !physical {
                groups[0].profiles[0].reminder = SIMReminder(
                    nextAt: Date().addingTimeInterval(3600), repeatDays: nil, content: "Renew the plan"
                )
            }
        default: break
        }
        connections["device-1"] = connection
        if includesHistory {
            communicationLines = groups[0].profiles.map { profile in
                CommunicationLine(profileId: profile.iccid, modemId: "device-1", label: profile.name, number: profile.number ?? "",
                                  region: "CN", kind: "esim", seId: profile.seId, deletionState: "", successorId: "",
                                  messageCount: profile.enabled ? 0 : 2, callCount: 0, present: true,
                                  active: profile.enabled, canMessage: profile.enabled, canCall: profile.enabled)
            }
        }
    }

    private static func notification(sequence: String, operation: String, seID: String = "se-a") -> ESIMNotification {
        ESIMNotification(seId: seID, seLabel: seID, seEid: nil, sequenceNumber: sequence, iccid: "8986000000000000001", smdp: "smdp.example", operation: operation)
    }
    static func profile(se: String, iccid: String, name: String, active: Bool) -> ESIMProfile {
        .init(seId: se, seLabel: se, seEid: nil, name: name, number: active ? "+8613800000000" : nil, serviceProviderName: "Example Mobile", iccid: iccid,
              isdPAID: "A0000005591010", icon: "", profileName: name, profileNickname: nil, profileState: active ? 1 : 0,
              profileStateName: active ? "enabled" : "disabled", profileClass: "operational", profileOwner: .init(mcc: "460", mnc: "00", gid1: nil, gid2: nil), regionCode: "CN", reminder: nil)
    }
    static func transferProfile(_ name: String, supported: Bool = true, enabled: Bool = true) -> TransferProfile {
        TransferProfile(id: name, seId: "se-a", type: .esim, name: name, serviceProviderName: "Example Mobile",
                        iccid: name, icon: nil, regionCode: "CN", enabled: enabled, supported: supported,
                        unsupportedReason: supported ? nil : "Carrier does not support transfer", carrierName: nil)
    }
    func setStatus(_ suffix: String, _ status: Int) { requestStatus[suffix] = status }
    func setConnectionFixture(_ value: ConnectionFixture, modemID: String = "device-1") { connections[modemID] = value }
    func currentConnections(_ id: String = "device-1") -> ConnectionFixture { connections[id] ?? ConnectionFixture() }
    func setCapabilities(_ value: [String]) { capabilities = value }
    func setModemSettings(_ value: ModemSettingsFixture, modemID: String = "device-1") { modemSettings[modemID] = value }
    func currentModemSettings(_ id: String = "device-1") -> ModemSettingsFixture { settingsFixture(id) }
    func setElements(_ values: [SecureElement]) { elements = values }
    func setProfilesData(_ data: Data?) { profilesOverride = data }
    func setCommunicationLines(_ lines: [CommunicationLine]) { communicationLines = lines }
    func setTransferProfiles(_ values: [TransferProfile]) { transferProfilesOverride = values }
    func setDiscoveries(_ values: [ESIMDiscovery]) { discoveries = values }
    func setConfirmation(_ value: Bool) { requireConfirmation = value }
    func holdNext(_ suffix: String) { holdSuffix = suffix }
    func holdNextSocketSend() { holdSocketSend = true }
    func setPreviewCancellationResponse(_ response: ESIMServerMessage?) { previewCancellationResponse = response }
    func waitForPreviewRejection() async {
        if !previewRejected { await withCheckedContinuation { previewRejectionWaiter = $0 } }
    }
    func waitForHeldRequest() async { if held == nil { await withCheckedContinuation { arrival = $0 } } }
    func release() { held?.resume(); held = nil }
    func allRequests() -> [URLRequest] { requests }
    func allMessages() -> [Data] { messages }
    func emitRaw(_ text: String) { for session in sessions.values { session.buffer.push(Data(text.utf8)) } }
    func disconnectSessions() { for session in sessions.values { session.buffer.close() }; sessions = [:] }

    func respond(_ request: URLRequest) async throws -> BackendHTTPResponse {
        requests.append(request)
        if scenario == .connectionProxyCheck, request.httpMethod == "POST",
           request.url?.path.hasSuffix("/wifi-calling/connectivity-checks") == true {
            try await Task.sleep(for: .seconds(4))
        }
        if scenario == .peerApprovals, request.httpMethod == "POST", request.url?.path.contains("/esim-transfer-requests/") == true {
            let decision = try JSONDecoder().decode(PeerTransferDecision.self, from: request.httpBody ?? Data())
            guard peerApprovalRound == 0, decision.phase == .authorization, decision.revision == 1 else {
                return HTTPProblem.response(status: 409, code: "transfer_request_expired", detail: "Request already answered")
            }
            if decision.accept {
                guard let selection = decision.selection, selection.sourceType == .modem, selection.sourceId == "device-2", selection.profileId == "Shared line" else {
                    return HTTPProblem.response(status: 400, code: "transfer_invalid_request", detail: "Source selection required")
                }
            }
            peerApprovalRound += 1
            let ended = peerRequest(phase: .ended, outcome: decision.accept ? .completed : .failed)
            let snapshot = try JSONEncoder().encode(PeerTransferSnapshot(type: .requests, requests: [ended]))
            for session in sessions.values where session.kind == .peerEvents { session.buffer.push(snapshot) }
            return BackendHTTPResponse(data: Data(), status: 204)
        }
        if scenario == .delayedSIMPIN, request.httpMethod == "GET", let path = request.url?.path, path.hasSuffix("/sim-pin"),
           requests.dropLast().contains(where: { $0.httpMethod == "GET" && $0.url?.path == path }) {
            try await Task.sleep(for: .seconds(6))
        }
        if scenario == .delayedSettings, request.httpMethod == "GET", let path = request.url?.path,
           path.contains("/network-settings/") || path.hasSuffix("/settings") {
            try await Task.sleep(for: .seconds(2))
        }
        if scenario == .delayedProfiles, let path = request.url?.path, path.hasSuffix("/secure-elements") || path.hasSuffix("/esim-profiles") {
            try await Task.sleep(for: .seconds(3))
        }
        if scenario == .delayedDiscoveries, request.url?.path.hasSuffix("/esim-discoveries") == true {
            try await Task.sleep(for: .seconds(5))
        }
        if scenario == .delayedDeletion || scenario == .deletionFailure,
           request.httpMethod == "DELETE", request.url?.path.contains("/esim-profiles/") == true {
            try await Task.sleep(for: .seconds(8))
            if scenario == .deletionFailure {
                return HTTPProblem.response(status: 503, code: "remote_error", detail: "Fixture error")
            }
        }
        if scenario == .delayedActivation || scenario == .activationFailure,
           request.httpMethod == "PUT", request.url?.path.hasSuffix("/active-esim-profile") == true {
            try await Task.sleep(for: .seconds(8))
            if scenario == .activationFailure {
                return HTTPProblem.response(status: 503, code: "remote_error", detail: "Fixture error")
            }
        }
        let response = try response(request)
        if let suffix = holdSuffix, request.url?.path.hasSuffix(suffix) == true {
            holdSuffix = nil
            await withCheckedContinuation { held = $0; arrival?.resume(); arrival = nil }
        }
        return response
    }
    private func response(_ request: URLRequest) throws -> BackendHTTPResponse {
        let path = request.url?.path ?? "", method = request.httpMethod ?? "GET"
        for (suffix, status) in requestStatus where path.hasSuffix(suffix) && status >= 400 {
            let code = status == 401 ? "invalid_session" : "remote_error"
            return HTTPProblem.response(status: status, code: code, detail: "Fixture error")
        }
        if path.hasSuffix("/license") { return HTTPProblem.response(status: 404, code: "resource_not_found", detail: "Not found") }
        if path.hasSuffix("/app") { return raw(#"{"version":"1","commit":"fixture","channel":"stable","target":"linux-arm64","distribution":"local"}"#) }
        if path.hasSuffix("/capabilities") { return try reply(["features": capabilities]) }
        if method == "GET", path.hasSuffix("/wifi-calling/proxies") { return try reply([wifiProxy].compactMap { $0 }) }
        if (method == "POST" && path.hasSuffix("/wifi-calling/proxies"))
            || (method == "PUT" && path.hasSuffix("/wifi-calling/proxies/fixture-proxy")) {
            struct ProxySettings: Decodable {
                let name: String
                let host: String
                let port: Int
                let username: String
            }
            let proxy = try JSONDecoder().decode(ProxySettings.self, from: request.httpBody ?? Data())
            let saved = WiFiProxy(id: "fixture-proxy", name: proxy.name, host: proxy.host, port: proxy.port,
                                  username: proxy.username, hasPassword: !proxy.username.isEmpty)
            wifiProxy = saved
            return try reply(saved)
        }
        if method == "GET" {
            if path.hasSuffix("/contacts") { return raw(#"{"items":[]}"#) }
            if path.hasSuffix("/sim-profiles") { return try reply(["items": communicationLines]) }
            if scenario == .automations, path.hasSuffix("/modems/device-1/automations") {
                return physical
                    ? raw(#"{"items":[{"profileId":"8986000000000000001","actionType":"sms","nextAt":"2099-01-02T12:00:00Z"}]}"#)
                    : raw(#"{"items":[{"profileId":"8986000000000000002","seId":"se-a","actionType":"data","nextAt":null}]}"#)
            }
            if scenario == .automations, path.contains("/sim-profiles/"), path.hasSuffix("/automations") {
                if physical, path.hasSuffix("/8986000000000000001/automations") {
                    return raw(#"{"items":[{"id":"sms","modemId":"device-1","nextAt":"2099-01-02T12:00:00Z","action":{"type":"sms","to":"+12025550123","text":"Fixture message","wifiCallingOnly":true},"running":false,"restoring":false}]}"#)
                }
                if !physical, path.hasSuffix("/8986000000000000002/automations") {
                    return raw(#"{"items":[{"id":"data","modemId":"device-1","seId":"se-a","nextAt":null,"action":{"type":"data","bytes":1024},"running":false,"restoring":false}]}"#)
                }
                return raw(#"{"items":[]}"#)
            }
            if path.hasSuffix("/message-threads") || path.hasSuffix("/api/v1/calls") { return raw(#"{"items":[],"nextCursor":""}"#) }
            if path.hasSuffix("/calls") { return raw("[]") }
            if path.hasSuffix("/conversations") { return raw(#"{"backendId":"fixture-detail","revision":0,"unreadCount":0,"items":[]}"#) }
        }
        if path.hasSuffix("/auth/sessions/current") { return raw("", status: 204) }
        if path.hasSuffix("/auth/methods") { return raw(AuthenticationFixture.methods(required: false)) }
        let parts = path.components(separatedBy: "/")
        if method == "GET", parts.dropLast().last == "esim-download-records", let iccid = parts.last, !iccid.isEmpty {
            guard iccid == "8986000000000000002" else {
                return HTTPProblem.response(status: 404, code: "esim_download_record_not_found", detail: "No download record")
            }
            return try reply(["iccid": iccid, "name": "Travel", "smdp": "smdp.example",
                              "matchingId": "000042", "confirmationCode": "", "downloadedAt": "2026-05-03T12:00:00Z"])
        }
        if path.contains("/websheets/"), path.hasSuffix("/callback"), method == "POST" {
            let callback = try JSONDecoder().decode(CarrierCallback.self, from: request.httpBody ?? Data())
            let sheetID = parts.dropLast().last ?? ""
            for id in Array(connections.keys) {
                if let response = connections[id]?.callback(callback, id: sheetID) { return response }
            }
        }
        let modemIndex = parts.firstIndex(of: "modems")
        let modemID = modemIndex.flatMap { parts.indices.contains($0 + 1) ? parts[$0 + 1] : nil } ?? "device-1"
        if path.hasSuffix("/modems") { return try reply([modem("device-1"), modem("device-2")]) }
        if path.hasSuffix("/modems/" + modemID) { return try reply(modem(modemID)) }
        if let modemIndex, parts.indices.contains(modemIndex + 1) {
            var settings = settingsFixture(modemID)
            defer { modemSettings[modemID] = settings }
            let resource = "/" + parts.dropFirst(modemIndex + 2).joined(separator: "/")
            let pinKey = "\(modemID):\(slot):\(activeSE):\(groups.flatMap(\.profiles).first { $0.enabled }?.iccid ?? "")"
            var pin = pinFixtures[pinKey] ?? SIMPINFixture(locked: locked, token: pinKey)
            if let result = try pin.respond(request, resource: resource) {
                pinFixtures[pinKey] = pin
                locked = pin.lock != .unlocked
                return result
            }
            if let result = try settings.respond(request, resource: resource) { return result }
            var connection = currentConnections(modemID)
            defer { connections[modemID] = connection }
            if let result = try connection.respond(request, resource: resource, modemID: modemID,
                                                   iccid: modem(modemID).sim.identifier, airplane: settings.airplaneEnabled) { return result }
        }
        if path.hasSuffix("/secure-elements") {
            let visible = scenario == .singleHardware ? Array(elements.prefix(1)) : elements
            return try reply(SecureElements(ses: visible))
        }
        if path.hasSuffix("/esim-profiles"), method == "GET" {
            if scenario == .unavailableProfiles { return HTTPProblem.response(status: 503, code: "remote_error", detail: "Fixture error") }
            if let profilesOverride { return BackendHTTPResponse(data: profilesOverride, status: 200) }
            if scenario == .profileRefresh,
               requests.filter({ $0.httpMethod == "GET" && $0.url?.path == path }).count > 1 {
                groups[0].profiles[1].name = "Travel Refreshed"
            }
            return try reply(ESIMProfiles(ses: groups))
        }
        if path.hasSuffix("/sim-slot-selection"), method == "PUT" {
            slot = try JSONDecoder().decode([String: Int].self, from: request.httpBody ?? Data())["slot"] ?? slot
            return raw("", status: 204)
        }
        if path.hasSuffix("/active-esim-profile"), method == "PUT" {
            let iccid = try JSONDecoder().decode([String: String].self, from: request.httpBody ?? Data())["iccid"]
            guard let si = parts.firstIndex(of: "secure-elements"), parts.indices.contains(si + 1),
                  let g = groups.firstIndex(where: { $0.id == parts[si + 1] }),
                  let p = groups[g].profiles.firstIndex(where: { $0.iccid == iccid }) else {
                return HTTPProblem.response(status: 404, code: "esim_profile_not_found", detail: "Profile unavailable")
            }
            for pi in groups[g].profiles.indices { groups[g].profiles[pi].profileState = pi == p ? 1 : 0 }
            activeSE = groups[g].id
            return raw("", status: 204)
        }
        if path.hasSuffix("/msisdn") {
            number = try JSONDecoder().decode([String: String].self, from: request.httpBody ?? Data())["number"] ?? number
            if !physical {
                for group in groups.indices where groups[group].id == activeSE {
                    for profile in groups[group].profiles.indices where groups[group].profiles[profile].enabled {
                        groups[group].profiles[profile].number = number
                    }
                }
            }
            return raw("", status: 204)
        }
        if path.contains("/reminder") {
            let value: SIMReminder?
            if method == "DELETE" { value = nil }
            else {
                let decoder = JSONDecoder(); decoder.dateDecodingStrategy = .iso8601
                let submission = try decoder.decode(ReminderSubmission.self, from: request.httpBody ?? Data())
                value = .init(nextAt: submission.scheduledAt, repeatDays: submission.repeatDays, content: submission.content)
            }
            if path.contains("/sims/") { physicalReminder = value }
            else if let (g, p) = profileLocation(parts) { groups[g].profiles[p].reminder = value }
            return try value.map { try reply($0) } ?? raw("", status: 204)
        }
        if let (g, p) = profileLocation(parts) {
            if path.hasSuffix("/nickname") {
                groups[g].profiles[p].name = try JSONDecoder().decode([String: String].self, from: request.httpBody ?? Data())["nickname"] ?? ""

            } else if method == "DELETE" {
                if groups[g].profiles[p].enabled { return HTTPProblem.response(status: 409, code: "remote_error", detail: "Active profile") }
                let profile = groups[g].profiles[p]
                communicationLines = communicationLines.map { line in
                    guard line.id == profile.iccid else { return line }
                    return CommunicationLine(profileId: line.profileId, modemId: line.modemId, label: line.label, number: line.number,
                                             region: line.region, kind: line.kind, seId: line.seId, deletionState: "deleted", successorId: "",
                                             messageCount: line.messageCount, callCount: line.callCount,
                                             present: false, active: false, canMessage: false, canCall: false)
                }
                groups[g].profiles.remove(at: p)
            }
            return raw("", status: 204)
        }
        if path.hasSuffix("/esim-discoveries") { return try reply(discoveries) }
        if path.hasSuffix("/esim-transfers/sources") {
            return try reply(TransferSources(sources: [.init(type: .modem, id: "device-2", name: "Source modem", detail: "Example Mobile", requiresSourceImei: false), .init(type: .ccid, id: "reader-1", name: "USB reader", detail: nil, requiresSourceImei: true)], ccidError: nil))
        }
        if path.hasSuffix("/esim-transfers/source-profiles") {
            if let transferProfilesOverride { return try reply(transferProfilesOverride) }
            return try reply([TransferProfile(id: "source-profile", seId: "se-a", type: .esim, name: "Source profile", serviceProviderName: "Example Mobile", iccid: "8986000000000000099", icon: nil, regionCode: "CN", enabled: true, supported: true, unsupportedReason: nil, carrierName: nil)])
        }
        if path.hasSuffix("/notifications") { return try reply(ESIMNotifications(ses: notifications)) }
        if path.contains("/notifications/"), method == "DELETE" {
            guard let si = parts.firstIndex(of: "secure-elements"), parts.indices.contains(si + 1),
                  let sequence = parts.last,
                  let index = notifications.firstIndex(where: { $0.id == parts[si + 1] }) else {
                return HTTPProblem.response(status: 404, code: "resource_not_found", detail: "Not found")
            }
            let group = notifications[index]
            notifications[index] = ESIMNotificationGroup(id: group.id, label: group.label, eid: group.eid,
                notifications: group.notifications.filter { $0.sequenceNumber != sequence })
            return raw("", status: 204)
        }
        if path.hasSuffix("/deliveries") || path.hasSuffix("/callback") { return raw("", status: 204) }
        return HTTPProblem.response(status: 404, code: "resource_not_found", detail: "Not found")
    }
    func socket(_ request: URLRequest) throws -> BackendSocket {
        requests.append(request)
        let path = request.url?.path ?? ""
        for (suffix, status) in requestStatus where path.hasSuffix(suffix) && status >= 400 {
            throw BackendFailure(status: status, code: "socket_handshake", message: "Fixture handshake error")
        }
        let id = UUID(), buffer = DetailFixtureBuffer()
        let kind: SocketKind
        if path.contains("esim-transfer-requests") { kind = .peerEvents }
        else if path.contains("sim-application") { kind = .simApplication }
        else if path.contains("esim-transfers") { kind = .transfer }
        else { kind = .download }
        sessions[id] = (buffer, kind, "se-a")
        if kind == .peerEvents {
            let requests = scenario == .peerApprovals ? [peerRequest(phase: .authorization)] : []
            buffer.push(try JSONEncoder().encode(PeerTransferSnapshot(type: .requests, requests: requests)))
        }
        if kind == .simApplication { buffer.push(Data(#"{"type":"status","available":true,"profileIccid":"8986000000000000001","menu":{"kind":"root","title":"SIM services","items":[{"id":1,"label":"Balance"},{"id":2,"label":"Enter code"},{"id":3,"label":"Yes or no"},{"id":4,"label":"Confirm"}]}}"#.utf8)) }
        return BackendSocket(send: { data in try await self.send(data, sessionID: id) }, receive: { try await buffer.receive() }, close: { buffer.close() })
    }
    private func send(_ data: Data, sessionID: UUID) async throws {
        if holdSocketSend {
            holdSocketSend = false
            await withCheckedContinuation { held = $0; arrival?.resume(); arrival = nil }
            throw URLError(.networkConnectionLost)
        }
        messages.append(data)
        guard var session = sessions[sessionID] else { throw CancellationError() }
        struct Command: Decodable {
            let type: ESIMMessageType
            let seId: String?
            let accept: Bool?
            let itemId: Int?
            let sourceType: TransferSource.Kind?
        }
        let command = try JSONDecoder().decode(Command.self, from: data)
        if command.type == .cancel { session.buffer.close(); sessions[sessionID] = nil; return }
        if session.kind == .simApplication {
            func emit(_ text: String) { session.buffer.push(Data(text.utf8)) }
            switch command.itemId {
            case 1: emit(#"{"type":"display_text","text":"Balance: 10.00","userClear":true}"#)
            case 2: emit(#"{"type":"input","text":"Enter code","minLength":1,"maxLength":8,"hideInput":true}"#)
            case 3: emit(#"{"type":"inkey","text":"Continue?","yesNo":true}"#)
            case 4: emit(#"{"type":"confirm","text":"Run SIM service?","command":"send_sms"}"#)
            default: break
            }
            return
        }
        func emit(_ message: ESIMServerMessage) throws {
            session.buffer.push(try JSONEncoder().encode(message))
        }
        switch command.type {
        case .source where command.sourceType == .sigmo:
            session.kind = .sigmoTransfer
            sessions[sessionID] = session
            try emit(.init(type: .progress, stage: .waitingAuthorization))
            try emit(.init(type: .sourceSelected, version: ESIMFlowProtocol.peerVersion,
                           sourceProfile: Self.transferProfile("Source profile"), sourceName: "Source Sigmo"))
            try emit(.init(type: .progress, stage: .preparing))
            try emit(.init(type: .completed))
        case .source:
            try emit(.init(type: .sourceReady, version: ESIMFlowProtocol.remoteCardVersion))
        case .profiles:
            try emit(.init(type: .profiles, profiles: [Self.transferProfile("Demo SIM")]))
        case .start:
            session.seID = command.seId ?? "se-a"
            sessions[sessionID] = session
            try emit(.init(type: .progress, stage: .authenticatingClient))
            let profile = ESIMPreview(iccid: "8986000000000000003", serviceProviderName: "Example Mobile",
                                      profileName: "Downloaded", profileNickname: nil, profileState: "disabled",
                                      profileOwner: .init(mcc: "460", mnc: "00", gid1: nil, gid2: nil), icon: nil, regionCode: nil)
            try emit(.init(type: .preview, profile: profile))
            if session.kind == .transfer {
                let input = TransferPrompt(text: "Confirm transfer", acceptLabel: nil, rejectLabel: nil,
                                           freeText: true, freeTextHint: "Verification code")
                try emit(.init(type: .userInput, input: input))
            }
        case .confirm where command.accept == false:
            previewRejected = true
            previewRejectionWaiter?.resume()
            previewRejectionWaiter = nil
            if let previewCancellationResponse { try emit(previewCancellationResponse) }
        case .confirm where requireConfirmation:
            try emit(.init(type: .confirmationCodeRequired))
        case .userInput:
            try emit(.init(type: .sourceDeletion, iccid: "8986000000000000099"))
        case .sourceDeletion where command.accept == false:
            try emit(.init(type: .error, message: "Source deletion declined"))
        case .confirm, .confirmationCode, .sourceDeletion:
            let iccid = "898600000000000000\(nextProfile)"
            nextProfile += 1
            if let g = groups.firstIndex(where: { $0.id == session.seID }) { groups[g].profiles.append(Self.profile(se: session.seID, iccid: iccid, name: "Downloaded", active: false)) }
            try emit(.init(type: .progress, stage: .installing))
            try emit(.init(type: .completed))
        default:
            break
        }
    }
    private func peerRequest(phase: PeerTransferPhase, outcome: PeerTransferOutcome? = nil) -> PeerTransferRequest {
        let approved = phase == .running || outcome == .completed
        return PeerTransferRequest(id: "fixture-peer-request", revision: phase == .authorization ? 1 : 3,
            phase: phase, remoteAddress: "192.168.1.2", target: PeerTransferTarget(name: "Remote target", imei: "123456789012345", eid: String(repeating: "1", count: 32)),
            sourceName: approved ? "Source modem" : nil, profile: approved ? Self.transferProfile("Shared line") : nil,
            stage: nil, outcome: outcome, expiresAt: "2099-01-01T00:00:00Z",
            sources: phase == .authorization ? [PeerTransferSourceOption(
                source: TransferSource(type: .modem, id: "device-2", name: "Source modem", detail: nil, requiresSourceImei: false),
                profiles: [Self.transferProfile("Shared line")])] : nil)
    }
    private func settingsFixture(_ id: String) -> ModemSettingsFixture {
        if let settings = modemSettings[id] { return settings }
        var settings = ModemSettingsFixture()
        switch scenario {
        case .unavailableSettings: settings.statuses["GET /network-settings/bands"] = 503
        case .unsupportedSettings:
            settings.airplaneSupported = false
            settings.mode = .init(allowed: 4, preferred: 0)
            settings.supportedModes = Array(settings.supportedModes.prefix(1))
        case .settingsWriteFailure: settings.failNextWrite = true
        default: break
        }
        return settings
    }

    private func modem(_ id: String) -> Modem {
        let settings = settingsFixture(id)
        let connection = currentConnections(id)
        let defaultName = modemNames[id] ?? (id == "device-1" ? "Home Modem" : "Source Modem")
        let profileICCID = groups.first { $0.id == activeSE }?.profiles.first { $0.enabled }?.iccid ?? "8986000000000000001"
        let icon = scenario == .networkCardBranding ? Self.networkCardLogo(slot: slot) : nil
        let sim = SIMSlot(slot: slot, active: true, operatorName: "Example Mobile", operatorIdentifier: "46000", regionCode: "CN", identifier: slot == 1 ? profileICCID : "8986000000000000099", icon: icon, reminder: physicalReminder)
        let slots = [SIMSlot(slot: 1, active: slot == 1, operatorName: "Example Mobile", operatorIdentifier: "46000", regionCode: "CN", identifier: "8986000000000000001"), SIMSlot(slot: 2, active: slot == 2, operatorName: "Travel", operatorIdentifier: "23410", regionCode: "GB", identifier: "8986000000000000099")]
        return Modem(id: id, name: settings.device.alias.isEmpty ? defaultName : settings.device.alias, manufacturer: "Quectel", primaryPort: "/dev/cdc-wdm0", firmwareRevision: "1.0", hardwareRevision: "1", number: number, state: locked ? "locked" : "registered", unlockRequired: locked ? "sim-pin" : "none", unlockSupported: locked, sim: sim,
                     slots: scenario == .singleHardware ? Array(slots.prefix(1)) : slots, accessTechnology: settings.airplaneEnabled ? nil : "lte", registrationState: settings.airplaneEnabled ? "" : connection.registrationState, registeredOperator: connection.registeredOperator, signalQuality: settings.airplaneEnabled ? 0 : 78, airplaneMode: settings.airplaneEnabled, simKind: physical ? .physical : .euicc, internetConnected: connection.internet.connected && !settings.airplaneEnabled, wifiCallingEnabled: connection.wifi.enabled, wifiCallingConnected: connection.wifi.connected, volteEnabled: connection.volte.enabled, volteConnected: connection.volte.connected && !settings.airplaneEnabled)
    }

    private static func networkCardLogo(slot: Int) -> String {
        // The first slot has a red logo and the second has a white logo.
        let png = slot == 1
            ? "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
            : "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4//8/AAX+Av4N70a4AAAAAElFTkSuQmCC"
        return "data:image/png;base64,\(png)"
    }

    private func profileLocation(_ parts: [String]) -> (Int, Int)? {
        guard let si = parts.firstIndex(of: "secure-elements"), parts.indices.contains(si + 1),
              let pi = parts.firstIndex(of: "esim-profiles"), parts.indices.contains(pi + 1),
              let g = groups.firstIndex(where: { $0.id == parts[si + 1] }),
              let p = groups[g].profiles.firstIndex(where: { $0.iccid == parts[pi + 1] }) else { return nil }
        return (g, p)
    }
    private func raw(_ text: String, status: Int = 200) -> BackendHTTPResponse { .init(data: Data(text.utf8), status: status) }
    private func reply<Value: Encodable>(_ value: Value) throws -> BackendHTTPResponse {
        let encoder = JSONEncoder(); encoder.dateEncodingStrategy = .iso8601
        return BackendHTTPResponse(data: try encoder.encode(value), status: 200)
    }
}
