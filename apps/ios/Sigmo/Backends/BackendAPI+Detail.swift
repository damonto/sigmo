import Foundation

struct ESIMDownloadRecord: Decodable, Sendable {
    let iccid: String
    let name: String
    let smdp: String
    let matchingId: String
    let confirmationCode: String
    @BackendTimestamp var downloadedAt: String
}

extension BackendAPI {
    func esimDownloadRecord(_ iccid: String, token: String?) async throws -> ESIMDownloadRecord? {
        do {
            let record: ESIMDownloadRecord = try await decode(["esim-download-records", iccid], token: token)
            guard record.iccid == iccid else { throw BackendFailure.local("api.invalidResponse") }
            return record
        } catch let error as BackendFailure where error.status == 404 && error.code == "esim_download_record_not_found" {
            return nil
        }
    }

    func secureElements(_ modem: String, token: String?) async throws -> SecureElements {
        try await decode(["modems", modem, "secure-elements"], token: token, timeout: .hardware)
    }
    func profiles(_ modem: String, token: String?) async throws -> ESIMProfiles {
        try await decode(["modems", modem, "esim-profiles"], token: token, timeout: .hardware)
    }
    func detailMutation(_ modem: String, path: [String], method: String, token: String?) async throws {
        _ = try await request(["modems", modem] + path, method: method, token: token, timeout: .hardware)
    }
    func detailMutation<Body: Encodable & Sendable>(_ modem: String, path: [String], method: String,
                                                   value: Body, token: String?) async throws {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        _ = try await request(["modems", modem] + path, method: method, body: encoder.encode(value), token: token, timeout: .hardware)
    }
    func discoverProfiles(_ modem: String, seID: String, token: String?) async throws -> [ESIMDiscovery] {
        try await decode(["modems", modem, "secure-elements", seID, "esim-discoveries"], method: "POST", token: token, timeout: .hardware)
    }
    func transferSources(_ modem: String, token: String?) async throws -> TransferSources {
        try await decode(["modems", modem, "esim-transfers", "sources"], token: token, timeout: .hardware)
    }
    func transferProfiles(_ modem: String, source: TransferSource, imei: String, token: String?) async throws -> [TransferProfile] {
        struct Submission: Encodable { let sourceType: TransferSource.Kind; let sourceId: String; let sourceImei: String }
        return try await decode(["modems", modem, "esim-transfers", "source-profiles"], method: "POST",
                                body: JSONEncoder().encode(Submission(sourceType: source.type, sourceId: source.id, sourceImei: imei)), token: token, timeout: .hardware)
    }
    func esimNotifications(_ modem: String, token: String?) async throws -> ESIMNotifications {
        try await decode(["modems", modem, "notifications"], token: token, timeout: .hardware)
    }
    func detailWiFi(_ modem: String, token: String?) async throws -> DetailWiFiSettings {
        try await decode(["modems", modem, "wifi-calling", "settings"], token: token, timeout: .hardware)
    }
    func carrierCallback(_ id: String, callback: CarrierCallback, token: String?) async throws {
        _ = try await request(["websheets", id, "callback"], method: "POST", body: JSONEncoder().encode(callback), token: token, timeout: .hardware)
    }
}

extension BackendAPI {
    func decidePeerTransfer(_ request: PeerTransferRequest, accept: Bool, selection: PeerTransferSelection?, token: String?) async throws {
        let body = try JSONEncoder().encode(PeerTransferDecision(phase: request.phase, revision: request.revision, accept: accept, selection: accept ? selection : nil))
        _ = try await self.request(["esim-transfer-requests", request.id, "decisions"], method: "POST", body: body, token: token)
    }
}
