import Foundation

// Future values still reach the protocol's existing fallback for each field.
protocol ESIMWireValue: RawRepresentable, Codable, Sendable where RawValue == String {
    static var unknown: Self { get }
}

extension ESIMWireValue {
    init(from decoder: any Decoder) throws {
        let rawValue = try decoder.singleValueContainer().decode(String.self)
        self = Self(rawValue: rawValue) ?? .unknown
    }
}

enum ESIMMessageType: String, ESIMWireValue {
    case source, profiles, start, progress, preview, confirm, websheet, cancel, completed, error, requests
    case sourceReady = "source_ready"
    case sourceSelected = "source_selected"
    case confirmationCode = "confirmation_code"
    case confirmationCodeRequired = "confirmation_code_required"
    case userInput = "user_input"
    case sourceDeletion = "source_deletion"
    case cardRequest = "card_request"
    case cardResponse = "card_response"
    case unknown
}

enum TransferErrorCode: String, ESIMWireValue {
    case remoteFailed = "transfer_remote_failed"
    case remoteUnsupported = "transfer_remote_unsupported"
    case resultUncertain = "transfer_result_uncertain"
    case unknown
}

// Provisioning libraries can introduce stages before the app has a localized label.
struct ESIMProgressStage: RawRepresentable, Codable, Hashable, Sendable {
    let rawValue: String
    static let authenticatingClient = Self(rawValue: "Authenticating Client")
    static let authenticatingServer = Self(rawValue: "Authenticating Server")
    static let installing = Self(rawValue: "Installing")
    static let waitingAuthorization = Self(rawValue: "waiting_authorization")
    static let waitingTransferApproval = Self(rawValue: "waiting_transfer_approval")
    static let preparing = Self(rawValue: "preparing")
    static let carrier = Self(rawValue: "carrier")
    static let websheet = Self(rawValue: "websheet")
    static let downloading = Self(rawValue: "downloading")
    static let enabling = Self(rawValue: "enabling")
    static let deleting = Self(rawValue: "deleting")
    static let completing = Self(rawValue: "completing")
}

struct TransferPrompt: Codable, Sendable {
    let text: String
    let acceptLabel: String?
    let rejectLabel: String?
    let freeText: Bool
    let freeTextHint: String?
}

struct ESIMServerMessage: Codable, Sendable {
    let type: ESIMMessageType
    var stage: ESIMProgressStage?
    var profile: ESIMPreview?
    var message: String?
    var input: TransferPrompt?
    var iccid: String?
    var websheet: CarrierWebsheet?
    var version: Int?
    var card: RemoteCardRequest?
    var profiles: [TransferProfile]?
    var sourceProfile: TransferProfile?
    var sourceName: String?
    var code: TransferErrorCode?
    var notificationPending: Bool?
    var recordNotSaved: Bool?
}

struct ESIMClientMessage: Encodable, Sendable {
    let type: ESIMMessageType
    var seId: String?
    var smdp: String?
    var activationCode: String?
    var confirmationCode: String?
    var sourceType: TransferSource.Kind?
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
    static let remoteCardVersion = 1

    enum Event {
        case source(TransferProfile)
        case progress(ESIMProgressStage?)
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
        if remote && !submitted && ![.sourceSelected, .progress, .error].contains(event.type) {
            throw invalid
        }
        switch event.type {
        case .sourceSelected where remote:
            guard !submitted, event.version == peerVersion, let profile = event.sourceProfile,
                  !profile.id.isEmpty, !profile.iccid.isEmpty, profile.supported, profile.type == .esim else { throw invalid }
            return .source(profile)
        case .progress:
            if transfer, (event.stage?.rawValue ?? "").isEmpty { throw invalid }
            return .progress(event.stage)
        case .preview:
            guard let profile = event.profile else { throw invalid }
            return .preview(profile)
        case .confirmationCodeRequired where !transfer: return .confirmation
        case .userInput where transfer:
            guard let input = event.input else { throw invalid }
            return .input(input)
        case .sourceDeletion where transfer && !remote:
            guard let iccid = event.iccid?.trimmingCharacters(in: .whitespacesAndNewlines), !iccid.isEmpty else { throw invalid }
            return .deletion(iccid)
        case .websheet where transfer:
            guard let sheet = event.websheet else { throw invalid }
            return .websheet(sheet, try CarrierWebsheetAddress.url(sheet, api: api))
        case .completed: return .completed
        case .error where transfer && event.code == .resultUncertain:
            return .failed(.local("peer.uncertain"))
        case .error where remote:
            switch event.code {
            case .remoteUnsupported: return .failed(.local("peer.unsupported"))
            default: return .failed(.local("peer.failed"))
            }
        case .error: return .failed(BackendFailure(code: "esim_flow", message: event.message ?? detailText("detail.operationFailed")))
        default: throw invalid
        }
    }
}
