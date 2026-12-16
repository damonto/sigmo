import Foundation
import Intents
import Observation

@MainActor @Observable final class CallCallbackRouter {
    #if compiler(>=6.4)
    @diagnose(DeprecatedDeclaration, as: ignored, reason: "iOS still delivers legacy audio call activities from Contacts and Recents")
    #endif
    static let legacyAudioActivityType = INStartAudioCallIntentIdentifier

    private struct CallbackRoutesFile: Codable {
        static let currentVersion = 2

        let version: Int
        let routes: [String: CallbackRoute]
    }
    private(set) var systemCallback: SystemCallbackRequest?
    @ObservationIgnored private var callbackRoutes: [String: CallbackRoute] = [:]
    @ObservationIgnored private var callbackResolution: (requestID: UUID, destination: SystemCallbackDestination)?
    private let fileURL: URL

    init(directory: URL) {
        fileURL = directory.appending(path: "callback-routes.data")
        if let data = try? Data(contentsOf: fileURL),
           let file = try? JSONDecoder().decode(CallbackRoutesFile.self, from: data),
           (1...CallbackRoutesFile.currentVersion).contains(file.version) {
            // Version 1's obsolete requiresSelection field is ignored by decoding.
            callbackRoutes = file.routes
        }
    }

    @discardableResult
    func requestCallback(_ activity: NSUserActivity, in state: CallsState) -> Bool {
        guard let intent = activity.interaction?.intent else { return false }
        return requestCallback(intent, in: state)
    }

    @discardableResult
    func requestCallback(_ intent: INIntent, in state: CallsState) -> Bool {
        let contacts: [INPerson]
        switch intent {
        case let intent as INStartCallIntent:
            guard intent.callCapability != .videoCall else { return false }
            if let requested = intent.contacts, !requested.isEmpty {
                contacts = requested
            } else {
                contacts = intent.callRecordToCallBack?.participants ?? []
            }
        default:
            guard let legacy = Self.legacyAudioContacts(from: intent) else { return false }
            contacts = legacy
        }
        return requestCallback(contacts: contacts, in: state)
    }

    #if compiler(>=6.4)
    @diagnose(DeprecatedDeclaration, as: ignored, reason: "iOS still delivers legacy audio call intents from Contacts and Recents")
    #endif
    private static func legacyAudioContacts(from intent: INIntent) -> [INPerson]? {
        (intent as? INStartAudioCallIntent)?.contacts
    }

    private func requestCallback(contacts: [INPerson], in state: CallsState) -> Bool {
        // Sigmo supports one remote phone number per call.
        guard contacts.count == 1,
              let handle = contacts.first?.personHandle, handle.type == .phoneNumber,
              let number = handle.value else { return false }
        let normalized = CallDigits.normalize(number)
        guard CallDigits.callable(normalized), !CallDigits.isService(normalized) else { return false }
        // The system can repeat an activity after its original request was consumed.
        if state.calls.values.contains(where: { !$0.endRequested && CallDigits.normalize($0.number) == normalized }) {
            return true
        }
        guard systemCallback?.number != normalized else { return true }
        // Keep the request until the root view has restored backend state and
        // selected the appropriate dialing surface.
        systemCallback = SystemCallbackRequest(number: normalized)
        return true
    }

    func callbackLine(for number: String, in state: CallsState) -> CallLine? {
        guard case .dial(_, let line) = callbackDestination(for: number, in: state) else { return nil }
        return line
    }

    func resolveSystemCallback(_ request: SystemCallbackRequest, in state: CallsState) async -> SystemCallbackDestination {
        if let callbackResolution, callbackResolution.requestID == request.id { return callbackResolution.destination }
        await state.store.refreshAll()
        let destination = callbackDestination(for: request.number, in: state)
        if systemCallback?.id == request.id { callbackResolution = (request.id, destination) }
        return destination
    }

    func consumeSystemCallback(_ request: SystemCallbackRequest) {
        guard systemCallback?.id == request.id else { return }
        systemCallback = nil
        callbackResolution = nil
    }

    private func callbackDestination(for number: String, in state: CallsState) -> SystemCallbackDestination {
        guard let route = callbackRoutes[CallDigits.normalize(number)],
              let session = state.store.sessions[route.line.backendID] else {
            return .home(number: number, backendID: nil)
        }
        guard let modem = session.modems.first(where: { $0.id == route.line.modemID }) else {
            return .home(number: number, backendID: session.id)
        }
        let line = CallLine(session: session, modem: modem)
        guard session.configuration.address.absoluteString == route.line.address,
              session.isOnline,
              modem.sim.active,
              modem.state != "locked",
              modem.sim.identifier == route.line.profileID,
              state.available(line) else {
            return .modem(number: number, backendID: session.id, modemID: modem.id)
        }
        return .dial(number: number, line: line)
    }

    func rememberCallbackRoute(number: String, line: CallLine, startedAt: String) throws {
        let key = CallDigits.normalize(number)
        let route = CallbackRoute(line: line, startedAt: startedAt)
        if let existing = callbackRoutes[key] {
            // Delayed events from an older call must not replace the last-used line.
            if existing.date > route.date || route == existing { return }
        }
        callbackRoutes[key] = route
        let file = CallbackRoutesFile(version: CallbackRoutesFile.currentVersion, routes: callbackRoutes)
        try JSONEncoder().encode(file).write(to: fileURL, options: .atomic)
    }
}
