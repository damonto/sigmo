import Foundation

struct NetworkRegistration: Codable, Sendable, Equatable {
    let mode: String
    let operatorCode: String?

    var automatic: Bool? {
        switch mode {
        case "automatic": true
        case "manual": false
        default: nil
        }
    }
}

struct NetworkOperator: Codable, Sendable, Equatable, Identifiable {
    var status: String
    var operatorName: String
    var operatorShortName: String
    let operatorCode: String
    var accessTechnologies: [String]
    var id: String { operatorCode }
    var name: String {
        [operatorName, operatorShortName, operatorCode].first { !$0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty } ?? operatorCode
    }

    // A PLMN may appear once per radio technology, but registration takes only its code.
    static func merged(_ operators: [Self]) -> [Self] {
        var result: [Self] = []
        for network in operators where !network.operatorCode.isEmpty {
            guard let index = result.firstIndex(where: { $0.id == network.id }) else {
                result.append(network)
                continue
            }
            if result[index].operatorName.isEmpty { result[index].operatorName = network.operatorName }
            if result[index].operatorShortName.isEmpty { result[index].operatorShortName = network.operatorShortName }
            for technology in network.accessTechnologies where !result[index].accessTechnologies.contains(technology) {
                result[index].accessTechnologies.append(technology)
            }
            let priority = ["Unknown", "Forbidden", "Available", "Current"]
            if (priority.firstIndex(of: network.status) ?? 0) > (priority.firstIndex(of: result[index].status) ?? 0) {
                result[index].status = network.status
            }
        }
        return result
    }
}

struct NetworkScan: Codable, Sendable {
    let id: String
    let status: String
    let networks: [NetworkOperator]?
    let errorCode: String?
}

struct InternetAPNProfile: Codable, Sendable, Equatable {
    var ipType: String
    var apnUsername: String
    var apnPassword: String
    var apnAuth: String

    var submission: Self {
        var value = self
        value.ipType = ipType.isEmpty ? "ipv4v6" : ipType
        value.apnAuth = apnAuth == "default" ? "" : apnAuth
        value.apnUsername = apnUsername.trimmingCharacters(in: .whitespacesAndNewlines)
        return value
    }
    var valid: Bool {
        [apnUsername, apnPassword].allSatisfy { $0.unicodeScalars.count <= 100 }
            && ["ipv4", "ipv6", "ipv4v6"].contains(ipType)
            && ["", "none", "pap", "chap", "pap|chap", "mschapv2"].contains(apnAuth)
    }
}

struct InternetPreferences: Codable, Sendable, Equatable {
    var apn: String
    var ipType: String
    var apnUsername: String
    var apnPassword: String
    var apnAuth: String
    var defaultRoute: Bool
    var proxyEnabled: Bool
    var alwaysOn: Bool
    var customDNS: [String] = []
    private(set) var dualDialEnabled: Bool?
    private(set) var secondaryAPN: String?
    // A missing profile reads the primary settings for compatibility with older servers.
    var secondaryProfile: InternetAPNProfile?

    var primaryProfile: InternetAPNProfile {
        get { .init(ipType: ipType, apnUsername: apnUsername, apnPassword: apnPassword, apnAuth: apnAuth) }
        set {
            // Keep both editors independent when editing an older dual-dial configuration.
            if usesDualDial, secondaryProfile == nil, newValue != primaryProfile { secondaryProfile = primaryProfile }
            ipType = newValue.ipType
            apnUsername = newValue.apnUsername
            apnPassword = newValue.apnPassword
            apnAuth = newValue.apnAuth
        }
    }
    var secondaryDraftProfile: InternetAPNProfile {
        get { secondaryProfile ?? primaryProfile }
        set { secondaryProfile = newValue }
    }
    var usesDualDial: Bool {
        get { dualDialEnabled ?? false }
        set {
            guard newValue != usesDualDial else { return }
            if secondaryProfile == nil {
                if newValue, secondaryAPNText.isEmpty { secondaryAPNText = apn }
                secondaryProfile = primaryProfile
            }
            dualDialEnabled = newValue ? true : nil
        }
    }
    var secondaryAPNText: String {
        get { secondaryAPN ?? "" }
        set { secondaryAPN = newValue.isEmpty ? nil : newValue }
    }
    var missingSecondaryAPN: Bool {
        usesDualDial && secondaryAPNText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    static var automatic: Self {
        Self(apn: "", ipType: "ipv4v6", apnUsername: "", apnPassword: "", apnAuth: "",
             defaultRoute: false, proxyEnabled: false, alwaysOn: false)
    }
    var submission: Self {
        var value = self
        value.secondaryAPNText = secondaryAPNText.trimmingCharacters(in: .whitespacesAndNewlines)
        value.apn = apn.trimmingCharacters(in: .whitespacesAndNewlines)
        value.primaryProfile = primaryProfile.submission
        value.secondaryProfile = secondaryProfile?.submission
        return value
    }
    var valid: Bool {
        let value = submission
        return !value.missingSecondaryAPN && value.apn.unicodeScalars.count <= 100 && value.primaryProfile.valid
            && value.secondaryAPNText.unicodeScalars.count <= 100 && value.secondaryProfile?.valid != false
    }
    var connectionOptions: InternetConnectionOptions {
        .init(defaultRoute: defaultRoute, proxyEnabled: proxyEnabled, alwaysOn: alwaysOn)
    }
}

struct InternetConnectionOptions: Codable, Sendable, Equatable {
    var defaultRoute: Bool
    var proxyEnabled: Bool
    var alwaysOn: Bool
    var customDNS: [String]?
}

struct InternetProxy: Codable, Sendable, Equatable {
    let enabled: Bool
    let username: String?
    let password: String?
    let httpAddress: String?
    let socks5Address: String?

    func url(socks: Bool) -> String? {
        guard enabled, let username, !username.isEmpty, let password, !password.isEmpty,
              let address = socks ? socks5Address : httpAddress, !address.isEmpty,
              var components = URLComponents(string: (socks ? "socks5h://" : "http://") + address),
              components.host?.isEmpty == false else { return nil }
        let allowed = CharacterSet.alphanumerics.union(CharacterSet(charactersIn: "-._~"))
        components.percentEncodedUser = username.addingPercentEncoding(withAllowedCharacters: allowed)
        components.percentEncodedPassword = password.addingPercentEncoding(withAllowedCharacters: allowed)
        return components.string
    }
}

struct InternetDialPath: Codable, Sendable, Equatable {
    let apn: String
    let interfaceName: String
    let connected: Bool
    let ipv4Addresses: [String]
    let ipv6Addresses: [String]
    let rxBytes: UInt64
    let txBytes: UInt64
}

enum InternetDialPolicy: String, Codable, Sendable {
    case active, unavailable, defaultConflict, routeConflict, hashConflict, unknown

    var conflictMessageKey: String? {
        switch self {
        case .defaultConflict, .routeConflict, .hashConflict: "connection.dual." + rawValue
        case .active, .unavailable, .unknown: nil
        }
    }

    init(from decoder: any Decoder) throws {
        let value = try decoder.singleValueContainer().decode(String.self)
        self = Self(rawValue: value) ?? .unknown
    }
}

struct InternetDualDial: Codable, Sendable, Equatable {
    let primary: InternetDialPath
    let secondary: InternetDialPath
    let ipv4: InternetDialPolicy
    let ipv6: InternetDialPolicy

    var connectedPaths: [InternetDialPath] { [primary, secondary].filter(\.connected) }
}

struct DetailInternet: Decodable, Sendable, Equatable {
    let dualDialSupported: Bool
    let dualDial: InternetDualDial?
    let status: String
    let preferences: InternetPreferences
    let sessionID: String?
    let proxy: InternetProxy?
    let interfaceName: String?
    let ipv4Addresses: [String]
    let ipv6Addresses: [String]
    let dns: [String]
    let durationSeconds: Int64?
    let txBytes: UInt64?
    let rxBytes: UInt64?
    let routeMetric: Int?

    var connected: Bool { status == "connected" }
    var knownStatus: Bool { ["connected", "disconnected"].contains(status) }

    private enum CodingKeys: String, CodingKey {
        case dualDialSupported, dualDial
        case status, proxy, interfaceName, ipv4Addresses, ipv6Addresses, dns
        case durationSeconds, txBytes, rxBytes, routeMetric
        case sessionID = "sessionId"
    }
    init(from decoder: Decoder) throws {
        let values = try decoder.container(keyedBy: CodingKeys.self)
        status = try values.decode(String.self, forKey: .status)
        if status == "connected" {
            let session = try values.decode(String.self, forKey: .sessionID)
            guard !session.isEmpty else {
                throw DecodingError.dataCorruptedError(forKey: .sessionID, in: values, debugDescription: "Connected modem has no Internet session ID.")
            }
            sessionID = session
        } else {
            sessionID = nil
        }
        preferences = try InternetPreferences(from: decoder)
        dualDialSupported = try values.decodeIfPresent(Bool.self, forKey: .dualDialSupported) ?? false
        dualDial = try values.decodeIfPresent(InternetDualDial.self, forKey: .dualDial)
        proxy = try values.decodeIfPresent(InternetProxy.self, forKey: .proxy)
        interfaceName = try values.decodeIfPresent(String.self, forKey: .interfaceName)
        ipv4Addresses = try values.decodeIfPresent([String].self, forKey: .ipv4Addresses) ?? []
        ipv6Addresses = try values.decodeIfPresent([String].self, forKey: .ipv6Addresses) ?? []
        dns = try values.decodeIfPresent([String].self, forKey: .dns) ?? []
        durationSeconds = try values.decodeIfPresent(Int64.self, forKey: .durationSeconds)
        txBytes = try values.decodeIfPresent(UInt64.self, forKey: .txBytes)
        rxBytes = try values.decodeIfPresent(UInt64.self, forKey: .rxBytes)
        routeMetric = try values.decodeIfPresent(Int.self, forKey: .routeMetric)
    }
}

struct InternetPublicInfo: Codable, Sendable, Equatable {
    let ip: String?
    let country: String?
    let organization: String?
    let isp: String?
}

enum InternetSpeedTestMode: String, Codable, Sendable {
    case single, multi
}

enum InternetSpeedTestSize: Int, CaseIterable, Sendable {
    case mb10 = 10, mb25 = 25, mb50 = 50, mb100 = 100
}

struct InternetSpeedTestRequest: Codable {
    let iccid: String
    let sizeMB: Int?
    var mode: InternetSpeedTestMode?
}

struct InternetSpeedTestResult: Codable, Sendable, Equatable {
    let downloadBps: Int64
    let uploadBps: Int64
    let testedAt: Date
    var mode: InternetSpeedTestMode?
}

struct InternetSpeedTestStatus: Codable, Sendable {
    let iccid: String
    let result: InternetSpeedTestResult?

    private enum CodingKeys: String, CodingKey { case iccid, result }

    func encode(to encoder: Encoder) throws {
        var values = encoder.container(keyedBy: CodingKeys.self)
        try values.encode(iccid, forKey: .iccid)
        try values.encode(result, forKey: .result)
    }
}

struct WiFiDirectUnderlay: Codable, Sendable, Equatable, Hashable {
    let mode: String
    var modemId: String? = nil
}

struct WiFiUnderlay: Codable, Sendable, Equatable, Hashable {
    let mode: String
    var modemId: String? = nil
    var proxyId: String? = nil
    var directUnderlay: WiFiDirectUnderlay? = nil
    static let system = Self(mode: "system")
    static let current = Self(mode: "self")
}

struct WiFiProxy: Codable, Identifiable, Sendable {
    let id: String
    let name: String
    let host: String
    let port: Int
    let username: String
    let hasPassword: Bool
}

struct WiFiProxySettings: Encodable, Sendable {
    let name: String
    let host: String
    let port: Int
    let username: String
    let password: String
}

struct WiFiProxyCheck: Decodable, Sendable {
    struct Step: Decodable, Sendable {
        let errorCode: String?
        let serverAddress: String?
        let relayAddress: String?
        let ip: String?
        let port: Int?
        let addresses: [String]?

        var message: String {
            guard let errorCode else { return "—" }
            return String(localized: String.LocalizationValue("connection.wifiProxy.errors." + errorCode))
        }

        var ipAndPort: String {
            guard let ip else { return message }
            guard let port else { return ip }
            return ip.contains(":") ? "[\(ip)]:\(port)" : "\(ip):\(port)"
        }
    }

    let tcp: Step
    let udp: Step
    let dns: Step
}

struct IMSConnectionProgress: Codable, Sendable, Equatable {
    struct Step: Codable, Sendable, Equatable {
        let stage: String
        let status: String
        let startedAt: String
    }

    struct Failure: Codable, Sendable, Equatable {
        let attempt: Int
        let stage: String
        let code: String
        let at: String
    }

    let attempt: Int
    let status: String
    let stage: String
    let stageStartedAt: String
    let retryAt: String?
    let steps: [Step]
    let lastFailure: Failure?

    var pending: Bool { status == "running" || status == "waiting" }
    var failed: Bool { status == "failed" }
}

enum ConnectionStatus: Equatable {
    case loading, unknown, connected, disconnected, connecting, failed
    case disabled, waitingForUplink, setupRequired, modemManaged

    var localizationKey: String {
        switch self {
        case .loading: "connection.loading"
        case .unknown: "common.unknown"
        case .connected: "common.connected"
        case .disconnected, .failed: "common.disconnected"
        case .connecting: "modem.value.connecting"
        case .disabled: "modem.value.disabled"
        case .waitingForUplink: "connection.waitingForUplink"
        case .setupRequired: "connection.setupRequired"
        case .modemManaged: "connection.modemManaged"
        }
    }

    static func ims(state: String, connected: Bool, progress: IMSConnectionProgress?) -> Self {
        if progress?.pending == true { return .connecting }
        if progress?.failed == true { return .failed }
        if connected { return .connected }
        return switch state {
        case "connected": .connected
        case "connecting": .connecting
        case "idle", "disconnected": .disconnected
        default: .unknown
        }
    }
}

struct DetailWiFiSettings: Codable, Sendable, Equatable {
    var enabled: Bool
    var underlay: WiFiUnderlay
    var connected: Bool
    var state: String
    var lastError: String?
    var durationSeconds: Int64 = 0
    var emergencyAddressUpdateAvailable = false
    var websheet: CarrierWebsheet? = nil
    var progress: IMSConnectionProgress? = nil

    var status: ConnectionStatus {
        if !enabled { return .disabled }
        if state == "waiting_for_uplink" { return .waitingForUplink }
        if state == "websheet_required" { return .setupRequired }
        return .ims(state: state, connected: connected, progress: progress)
    }
}

struct WiFiSubmission: Encodable, Sendable {
    let enabled: Bool
    let underlay: WiFiUnderlay
}

enum VoLTEDataPath: String, CaseIterable, Sendable {
    case qmap
    case legacy = "legacy_bam_dmux"
    case qualcomm410 = "qualcomm_410"

    var title: String {
        switch self {
        case .qmap: "QMAP"
        case .legacy: "Legacy BAM-DMUX"
        case .qualcomm410: "Qualcomm 410"
        }
    }
    var explanation: String { "connection.dataPath." + rawValue }
}

struct VoLTESettings: Codable, Sendable, Equatable {
    var enabled: Bool
    var connected: Bool
    var state: String
    var durationSeconds: Int64
    var modemRegistered: Bool
    var dataPath: String
    var progress: IMSConnectionProgress? = nil

    var modemManaged: Bool { !enabled && modemRegistered }
    var knownDataPath: Bool { dataPath == "mbim" || VoLTEDataPath(rawValue: dataPath) != nil }
    var status: ConnectionStatus {
        if modemManaged { return .modemManaged }
        if !enabled { return .disabled }
        return .ims(state: state, connected: connected, progress: progress)
    }
}

struct VoLTESubmission: Encodable, Sendable {
    let enabled: Bool
    let dataPath: String?
}

extension Modem {
    var networkSelectionName: String {
        if airplaneMode { return String(localized: "modem.airplane") }
        // This field describes the registered network, independently of the SIM brand.
        if let name = registeredOperator.displayName { return name }
        switch cellularRegistration {
        case .searching: return String(localized: "modem.value.searching")
        case .idle, .denied: return String(localized: "connection.noService")
        default: return String(localized: "common.unknown")
        }
    }
}
