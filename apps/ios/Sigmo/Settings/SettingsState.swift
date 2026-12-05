import Foundation
import Observation

@MainActor @Observable
final class SettingsState {
    let session: BackendSession
    private(set) var snapshot: SettingsResponse?
    var auth: SettingsFields = [:]
    var proxy: SettingsFields = [:]
    var channels: [String: SettingsFields] { snapshot?.values.channels ?? [:] }
    private(set) var failure: BackendFailure?
    private(set) var message: String?
    private(set) var busy = false
    // Clearing a page invalidates suspended work even when its session stays valid.
    @ObservationIgnored private var revision = 0

    init(session: BackendSession) {
        self.session = session
    }

    var channelSchemas: [NotificationSchema] {
        snapshot?.schema.channels.filter { $0.key.lowercased() != "webpush" } ?? []
    }

    var configuredChannels: [NotificationChannelOption] {
        channels.map { id, fields in
            let type = fields["type"]?.text ?? ""
            return NotificationChannelOption(
                id: id, type: type,
                typeLabel: channelSchemas.first { $0.key == type }?.label ?? type,
                name: fields["name"]?.text ?? id, enabled: fields["enabled"]?.bool == true
            )
        }.sorted {
            let order = $0.name.localizedCompare($1.name)
            return order == .orderedSame ? $0.id < $1.id : order == .orderedAscending
        }
    }

    var hasEnabledOTPChannel: Bool {
        let selected = auth["otpChannels"]?.strings ?? []
        return selected.contains { channels[$0]?["enabled"]?.bool == true }
    }

    var notificationDestinations: Set<String> {
        Set(snapshot?.values.notifications["channels"]?.strings ?? [])
    }

    subscript(section: SettingsSection) -> SettingsFields {
        get {
            switch section {
            case .authentication: auth
            case .proxy: proxy
            }
        }
        set {
            switch section {
            case .authentication: auth = newValue
            case .proxy: proxy = newValue
            }
            message = nil
        }
    }

    func fields(for section: SettingsSection) -> [SettingsField] {
        switch section {
        case .authentication: (snapshot?.schema.auth ?? []).filter { authFieldVisible($0.key) }
        case .proxy: snapshot?.schema.proxy ?? []
        }
    }

    func load(force: Bool = false) async {
        guard !busy, !Task.isCancelled, snapshot == nil || force else { return }
        let current = revision
        busy = true
        failure = nil
        defer { if current == revision { busy = false } }
        do {
            let response = try await session.protectedRequest { api, token in
                try await api.settings(token: token)
            }
            try check(current)
            acceptSettings(response)
            failure = nil
        } catch {
            report(error, revision: current)
        }
    }

    private func acceptSettings(_ response: SettingsResponse, savedSection: SettingsSection? = nil) {
        let saved = response.values
        let previous = snapshot?.values
        let channels = saved.channels ?? [:]
        // Keep explicit edits, and drop references to channels deleted on the server.
        if savedSection == .authentication || previous == nil || auth == previous?.auth {
            auth = saved.auth
        } else {
            auth["otpChannels"] = reconcileSelection(
                auth["otpChannels"], previous: previous?.auth["otpChannels"],
                saved: saved.auth["otpChannels"], channels: channels
            )
        }
        if savedSection == .proxy || previous == nil || proxy == previous?.proxy {
            proxy = saved.proxy
        }
        snapshot = response
    }

    private func reconcileSelection(
        _ draft: SettingValue?, previous: SettingValue?, saved: SettingValue?,
        channels: [String: SettingsFields]
    ) -> SettingValue? {
        if draft == previous { return saved }
        guard let draft else { return nil }
        return .list(draft.strings.filter { channels[$0] != nil })
    }

    func clear() {
        revision += 1
        busy = false
        snapshot = nil
        auth = [:]
        proxy = [:]
        failure = nil
        message = nil
    }

    func validation(for section: SettingsSection) -> String? {
        let values = self[section]
        if section == .authentication, values["mode"]?.text == "otp", !hasEnabledOTPChannel {
            return settingsText("settings.native.authProviderRequired")
        }
        return validation(fields: fields(for: section), values: values)
    }

    private func authFieldVisible(_ key: String) -> Bool {
        let mode = auth["mode"]?.text ?? "none"
        if key == "mode" { return true }
        if key.hasPrefix("access") { return mode == "cloudflare_access" }
        if key.hasPrefix("oidc") { return mode == "oidc" }
        return mode == "otp" && ["sessionMaxDays", "otpChannels"].contains(key)
    }

    func validation(fields: [SettingsField], values: SettingsFields) -> String? {
        for field in fields {
            let value = values[field.key] ?? .null
            if field.control == .number {
                if value.text.isEmpty && field.required != true { continue }
                guard let number = Int(value.text), field.min.map({ number >= $0 }) ?? true,
                      field.max.map({ number <= $0 }) ?? true else {
                    return String(
                        format: settingsText("settings.native.invalidNumber"),
                        settingsText(field.label), field.min ?? 0, field.max ?? Int.max
                    )
                }
            }
            guard field.required == true else { continue }
            let empty: Bool
            switch field.control {
            case .list, .channelList:
                empty = value.strings.allSatisfy { $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }
            case .toggle, .number:
                empty = false
            default:
                empty = value.text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            }
            if empty {
                return String(format: settingsText("settings.native.required"), settingsText(field.label))
            }
        }
        return nil
    }

    func save(_ section: SettingsSection) async {
        guard !busy, !Task.isCancelled, snapshot != nil else { return }
        if let invalid = validation(for: section) {
            failure = BackendFailure(code: "validation", message: invalid)
            return
        }
        let payloadFields = section == .authentication ? snapshot?.schema.auth ?? [] : fields(for: section)
        let payload = Self.payload(self[section], fields: payloadFields)
        let request = payload
        let current = revision
        busy = true
        failure = nil
        message = nil
        defer { if current == revision { busy = false } }
        do {
            let saved = try await session.protectedRequest { api, token in
                try await api.saveSettings(section, fields: request, token: token)
            }
            try check(current)
            acceptSettings(saved, savedSection: section)
            if section == .authentication {
                await session.refreshAfterSettingsChange()
            }
            try check(current)
        } catch {
            report(error, revision: current)
        }
    }

    func saveChannel(id: String?, type: String, name: String, fields: SettingsFields) async -> Bool {
        guard let schema = channelSchemas.first(where: { $0.key == type }) else { return false }
        let name = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !name.isEmpty, validation(fields: schema.fields, values: fields) == nil else { return false }
        var body = Self.payload(fields, fields: schema.fields)
        body["name"] = .text(name)
        if id == nil { body["type"] = .text(type) }
        let payload = body
        return await updateDeliverySettings { api, token in
            try await api.saveNotificationChannel(id: id, fields: payload, token: token)
        }
    }

    func setChannelEnabled(_ id: String, enabled: Bool) async {
        _ = await updateDeliverySettings { api, token in
            try await api.setNotificationChannelEnabled(id, enabled: enabled, token: token)
        }
    }

    func deleteChannel(_ id: String) async {
        _ = await updateDeliverySettings { api, token in
            try await api.deleteNotificationChannel(id, token: token)
        }
    }

    func setNotificationDestination(_ id: String, selected: Bool) async {
        guard channels[id]?["enabled"]?.bool == true else { return }
        var destinations = notificationDestinations
        guard destinations.contains(id) != selected else { return }
        // Disabled channels are hidden from the picker, but keep their routing when paused.
        if selected { destinations.insert(id) } else { destinations.remove(id) }
        let request = destinations.sorted()
        _ = await updateDeliverySettings { api, token in
            try await api.updateNotificationDestinations(request, token: token)
        }
    }

    func clearFailure() {
        failure = nil
    }

    private func updateDeliverySettings(
        _ request: @escaping @Sendable (BackendAPI, String?) async throws -> SettingsResponse
    ) async -> Bool {
        guard !busy, !Task.isCancelled, let previous = snapshot else { return false }
        let current = revision
        busy = true
        failure = nil
        defer { if current == revision { busy = false } }
        do {
            let saved = try await session.protectedRequest(request)
            try check(current)
            acceptSettings(saved)
            if previous.values.auth != saved.values.auth {
                await session.refreshAfterSettingsChange()
            }
            try check(current)
            return true
        } catch {
            report(error, revision: current)
            return false
        }
    }

    func testAuth() async {
        let mode = auth["mode"]?.text ?? "none"
        let providers = auth["otpChannels"]?.strings ?? []
        guard !busy, !Task.isCancelled, snapshot != nil,
              ["otp", "oidc", "cloudflare_access"].contains(mode),
              mode != "otp" || hasEnabledOTPChannel else { return }
        let current = revision
        busy = true
        failure = nil
        message = nil
        defer { if current == revision { busy = false } }
        do {
            let payload = Self.payload(auth, fields: snapshot?.schema.auth ?? [])
            switch mode {
            case "otp":
                try await testOTP(providers, revision: current)
            case "oidc":
                try await testOIDC(payload, revision: current)
            case "cloudflare_access":
                try await testCloudflareAccess(payload, revision: current)
            default:
                return
            }
        } catch is CancellationError {
            if !Task.isCancelled, current == revision {
                failure = .local("settings.authTestCancelled")
            }
        } catch {
            report(error, revision: current)
        }
    }

    private func testOTP(_ providers: [String], revision current: Int) async throws {
        try await session.protectedRequest { api, token in
            try await api.testAuthentication(providers, token: token)
        }
        try check(current)
        message = "settings.authTestOTPSuccess"
    }

    private func testOIDC(_ payload: SettingsFields, revision current: Int) async throws {
        let proof = try LoginProof()
        let oidcTest = try await session.protectedRequest { api, token in
            try await api.createOIDCTest(payload, state: proof.state, token: token)
        }
        try check(current)
        let callback = try await session.openAuthenticationTest(oidcTest.authorizationUrl)
        try check(current)
        let callbackCode = try proof.code(from: callback)
        guard callbackCode == oidcTest.id else {
            throw BackendFailure.local("auth.loginFailed")
        }
        let result = try await session.protectedRequest { api, token in
            try await api.oidcTest(oidcTest.id, token: token)
        }
        try check(current)
        try applyAuthTestResult(result, mode: "oidc")
    }

    private func testCloudflareAccess(_ payload: SettingsFields, revision current: Int) async throws {
        let result = try await session.protectedRequest { api, token in
            try await api.testCloudflareAccess(payload, token: token)
        }
        try check(current)
        try applyAuthTestResult(result, mode: "cloudflare_access")
    }

    private func applyAuthTestResult(_ result: SettingsAuthTestResult, mode: String) throws {
        guard result.status != "pending" else {
            throw BackendFailure.local("settings.authTestFailed")
        }
        if result.status == "succeeded" {
            message = mode == "oidc" ? "settings.authTestOIDCSuccess" : "settings.authTestAccessSuccess"
            return
        }
        let key: String
        switch result.reason {
        case "discovery_failed": key = "settings.authTestOIDCDiscoveryFailed"
        case "authorization_failed": key = "settings.authTestOIDCAuthorizationFailed"
        case "token_exchange_failed": key = "settings.authTestOIDCTokenExchangeFailed"
        case "token_invalid": key = "settings.authTestOIDCTokenInvalid"
        case "subject_not_allowed": key = "settings.authTestSubjectNotAllowed"
        case "access_assertion_missing": key = "settings.authTestAccessAssertionMissing"
        case "access_assertion_invalid": key = "settings.authTestAccessAssertionInvalid"
        default: key = "settings.authTestFailed"
        }
        let text: String
        if result.reason == "subject_not_allowed", let subject = result.subject {
            text = String(format: settingsText("settings.authTestSubjectNotAllowedFormat"), subject)
        } else {
            text = settingsText(key)
        }
        throw BackendFailure(code: key, message: text)
    }

    static func payload(_ values: SettingsFields, fields: [SettingsField]) -> SettingsFields {
        var result = values
        for field in fields {
            let value = values[field.key] ?? .null
            switch field.control {
            case .number:
                result[field.key] = Int(value.text).map(SettingValue.number)
            case .select:
                if value.text.isEmpty { result[field.key] = .text(field.options?.first?.value ?? "") }
            case .toggle:
                result[field.key] = .toggle(value.bool)
            case .list, .channelList:
                let strings = value.strings.map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
                result[field.key] = .list(strings.filter { !$0.isEmpty })
            default:
                break
            }
        }
        return result
    }

    private func check(_ current: Int) throws {
        try Task.checkCancellation()
        guard current == revision else { throw CancellationError() }
    }

    private func report(_ error: Error, revision current: Int) {
        guard current == revision else { return }
        if !session.canAccessDevices { clear() }
        guard !Task.isCancelled, !(error is CancellationError) else { return }
        failure = .wrapping(error)
    }
}
