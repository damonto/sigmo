import SwiftUI

@MainActor
enum ESIMPresentation {
    case idle
    case preparing(ESIMFlowState)
    case discoveries(ESIMFlowState)
    case presenting(ESIMFlowState, showDiscoveries: Bool)

    var active: Bool { if case .idle = self { false } else { true } }
    var preparing: ESIMFlowState? { if case .preparing(let state) = self { state } else { nil } }
    var available: ESIMFlowState? { if case .discoveries(let state) = self { state } else { nil } }
    var presented: ESIMFlowState? { if case .presenting(let state, _) = self { state } else { nil } }
    var showDiscoveries: Bool { if case .presenting(_, let show) = self { show } else { false } }

    mutating func cancelPreparation() {
        switch self {
        case .preparing(let flow):
            self = .idle
            flow.interrupt()
        case .discoveries: self = .idle
        case .presenting, .idle: break
        }
    }
}
