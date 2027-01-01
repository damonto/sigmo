import Foundation

enum ESIMFlowPhase: Equatable {
    case form, remoteAddress, sources, profiles, connecting, progress, preview, confirmation, userInput, sourceDeletion, websheet, completed, cancelled, failed
    var running: Bool {
        switch self {
        case .connecting, .progress, .preview, .confirmation, .userInput, .sourceDeletion, .websheet: true
        default: false
        }
    }
}

enum ESIMFlowStep {
    case form, remoteAddress, sources, profiles, connecting, progress
    case preview(ESIMPreview)
    case confirmation
    case userInput(TransferPrompt)
    case sourceDeletion(String)
    case websheet(CarrierWebsheet, URL)
    case completed, cancelled, failed

    var phase: ESIMFlowPhase {
        switch self {
        case .form: .form
        case .remoteAddress: .remoteAddress
        case .sources: .sources
        case .profiles: .profiles
        case .connecting: .connecting
        case .progress: .progress
        case .preview: .preview
        case .confirmation: .confirmation
        case .userInput: .userInput
        case .sourceDeletion: .sourceDeletion
        case .websheet: .websheet
        case .completed: .completed
        case .cancelled: .cancelled
        case .failed: .failed
        }
    }

    var prompt: TransferPrompt? { if case .userInput(let prompt) = self { prompt } else { nil } }
    var deletionICCID: String { if case .sourceDeletion(let id) = self { id } else { "" } }
    var websheet: CarrierWebsheet? { if case .websheet(let sheet, _) = self { sheet } else { nil } }
    var websheetURL: URL? { if case .websheet(_, let url) = self { url } else { nil } }
}

struct ESIMFlowTransition {
    private(set) var stepID = UUID()
    var sending = false
    var step: ESIMFlowStep = .form {
        didSet {
            // Consecutive prompts can have the same phase but different answers.
            stepID = UUID()
            sending = false
            confirmation = ""
            response = ""
        }
    }
    var confirmation = ""
    var response = ""
    private(set) var stage: ESIMProgressStage?
    private(set) var deletionRequested = false
    // The completed page still shows the profile after leaving the preview step.
    private var summary: ESIMPreview?
    var preview: ESIMPreview? { if case .preview(let profile) = step { profile } else { summary } }

    mutating func start() {
        self = Self()
        step = .connecting
    }

    mutating func apply(_ event: ESIMFlowProtocol.Event, transfer: Bool) {
        switch event {
        case .source:
            step = .progress
            stage = .preparing
        case .progress(let value):
            stage = value ?? stage
            if step.phase != .websheet { step = .progress }
        case .preview(let profile):
            summary = profile
            if !transfer { step = .preview(profile) }
        case .confirmation: step = .confirmation
        case .input(let prompt): step = .userInput(prompt)
        case .deletion(let iccid):
            deletionRequested = true
            step = .sourceDeletion(iccid)
        case .websheet(let sheet, let url): step = .websheet(sheet, url)
        case .completed: step = .completed
        case .failed: step = .failed
        }
    }
}
