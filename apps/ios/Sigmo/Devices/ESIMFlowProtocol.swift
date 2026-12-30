import Foundation

struct TransferPrompt: Decodable, Sendable {
    let text: String
    let acceptLabel: String?
    let rejectLabel: String?
    let freeText: Bool
    let freeTextHint: String?
}

struct ESIMServerMessage: Decodable, Sendable {
    let type: String
    let stage: String?
    let profile: ESIMPreview?
    let message: String?
    let input: TransferPrompt?
    let iccid: String?
    let websheet: CarrierWebsheet?
    var version: Int? = nil
    var card: RemoteCardRequest? = nil
    var profiles: [TransferProfile]? = nil
    var sourceProfile: TransferProfile? = nil
    var sourceName: String? = nil
    var code: String? = nil
    var notificationPending: Bool? = nil
    var recordNotSaved: Bool? = nil
}

struct ESIMClientMessage: Encodable, Sendable {
    let type: String
    var seId: String?
    var smdp: String?
    var activationCode: String?
    var confirmationCode: String?
    var sourceType: String?
    var sourceId: String?
    var profileId: String?
    var sourceImei: String?
    var sourceUrl: String?
    var accept: Bool?
    var code: String?
    var response: String?
    var version: Int?
    var card: RemoteCardReply?
}

enum ESIMFlowProtocol {
    static let peerVersion = 1

    enum Event {
        case source(TransferProfile)
        case progress(String?)
        case preview(ESIMPreview)
        case confirmation
        case input(TransferPrompt)
        case deletion(String)
        case websheet(CarrierWebsheet, URL)
        case completed
        case failed(BackendFailure)
    }

    static func validate(_ event: ESIMServerMessage, transfer: Bool, remote: Bool,
                         submitted: Bool, api: BackendAPI) throws -> Event {
        let invalid = BackendFailure.local("api.invalidResponse")
        switch event.type {
        case "source_selected" where remote:
            guard !submitted, event.version == peerVersion, let profile = event.sourceProfile,
                  !profile.id.isEmpty, !profile.iccid.isEmpty, profile.supported, profile.type == "esim" else { throw invalid }
            return .source(profile)
        case "progress": return .progress(event.stage)
        case "preview":
            guard let profile = event.profile else { throw invalid }
            return .preview(profile)
        case "confirmation_code_required" where !transfer: return .confirmation
        case "user_input" where transfer:
            guard let input = event.input else { throw invalid }
            return .input(input)
        case "source_deletion" where transfer:
            guard let iccid = event.iccid, !iccid.isEmpty else { throw invalid }
            return .deletion(iccid)
        case "websheet" where transfer:
            guard let sheet = event.websheet else { throw invalid }
            return .websheet(sheet, try CarrierWebsheetAddress.url(sheet, api: api))
        case "completed": return .completed
        case "error" where remote:
            switch event.code {
            case "transfer_result_uncertain": return .failed(.local("peer.uncertain"))
            case "transfer_remote_unsupported": return .failed(.local("peer.unsupported"))
            default: return .failed(.local("peer.failed"))
            }
        case "error": return .failed(BackendFailure(code: "esim_flow", message: event.message ?? detailText("detail.operationFailed")))
        default: throw invalid
        }
    }
}
