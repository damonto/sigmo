import SwiftUI

struct ModemNetworkOverview: View {
    enum Mode { case card, compact, slot }
    let mode: Mode
    let state: ModemDetailState
    let modem: Modem
    let switching: Bool
    let addingESIM: Bool
    let networkCardScrolled: Bool
    @Binding var networkCardHeight: CGFloat
    @Binding var confirmation: SIMSlot?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    private var session: BackendSession { state.session }

    var body: some View {
        switch mode {
        case .card: networkCard(modem)
        case .compact: compactNetworkBar(modem)
        case .slot: slotSection(modem)
        }
    }

    private func slotSection(_ modem: Modem) -> some View {
        Section("modem.sim") {
            LabeledContent {
                HStack(spacing: 12) {
                    networkItems(modem)
                }
            } label: { Text(modem.carrier) }
        }
    }

    private func networkCard(_ modem: Modem) -> some View {
        ModemNetworkCard(modem: modem, capabilities: session.capabilities ?? [], accent: .accentColor) {
            if let slots = modem.slots, slots.count > 1 {
                slotMenu(slots, selectedSlot: modem.sim.slot)
                    .buttonStyle(.bordered)
                    .buttonBorderShape(.capsule)
            }
        }
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { networkCardHeight = $0 }
        .opacity(networkCardScrolled ? 0 : 1)
        .allowsHitTesting(!networkCardScrolled)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("esimNetworkBar")
        .accessibilityHidden(networkCardScrolled)
    }

    private func compactNetworkBar(_ modem: Modem) -> some View {
        let carrier = modem.networkOverviewCarrier.map { Text(verbatim: $0) } ?? Text("detail.networkStatus")
        return ViewThatFits(in: .horizontal) {
            HStack(spacing: 12) {
                carrier.fixedSize()
                Spacer(minLength: 0)
                networkControls(modem)
            }
            VStack(spacing: 8) {
                carrier
                    .multilineTextAlignment(.center)
                    .fixedSize(horizontal: false, vertical: true)
                networkControls(modem)
            }
            .frame(maxWidth: .infinity)
        }
        .font(.subheadline)
        .padding(.horizontal, dynamicTypeSize.isAccessibilitySize ? 44 : 20)
        .padding(.vertical, 10)
        .frame(minHeight: 44)
        .glassBackground(in: Capsule())
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("esimCompactNetworkBar")
        .padding(.horizontal, 16)
        .padding(.top, 8)
    }

    private func networkControls(_ modem: Modem) -> some View {
        ViewThatFits(in: .horizontal) {
            HStack(spacing: 12) { networkItems(modem) }
            VStack(spacing: 8) { networkItems(modem) }
        }
    }

    @ViewBuilder private func networkItems(_ modem: Modem) -> some View {
        ModemStatusIcons(modem: modem, capabilities: session.capabilities ?? [])
        if let slots = modem.slots, slots.count > 1 {
            slotMenu(slots, selectedSlot: modem.sim.slot)
        }
    }

    private func slotMenu(_ slots: [SIMSlot], selectedSlot: Int) -> some View {
        Menu {
            ForEach(slots) { slot in
                Button { confirmation = slot } label: {
                    if slot.active {
                        Label("SIM \(slot.slot)", systemImage: "checkmark")
                    } else {
                        Text("SIM \(slot.slot)")
                    }
                }
                .disabled(slot.active)
                .accessibilityIdentifier("simSlot-\(slot.slot)")
            }
        } label: {
            HStack(spacing: 4) {
                if switching { ProgressView() }
                Text("SIM \(selectedSlot)")
                Image(systemName: "chevron.down").font(.caption)
            }
            .fixedSize()
        }
        .disabled(state.busy || switching || addingESIM)
        .accessibilityLabel(Text("detail.switchSlot"))
        .accessibilityValue("SIM \(selectedSlot)")
        .accessibilityIdentifier("simSlotPicker")
    }
}

extension ModemNetworkOverview {
    // Keep observation on the list even when it recycles the traffic row.
    struct Traffic<Content: View>: View {
        let state: ModemDetailState
        let tab: DetailTab
        let content: (InternetTrafficCard?) -> Content
        private var session: BackendSession { state.session }
        @State private var internetTraffic = InternetTrafficState()
        @State private var internetEgress: (target: InternetEgressTarget, info: InternetPublicInfo)?
        @Environment(\.scenePhase) private var scenePhase

        private var trafficTarget: ModemSIMTarget? {
            guard tab == .overview, scenePhase == .active, session.canAccessDevices,
                  let modem = state.modem, modem.state != "locked", !modem.airplaneMode else { return nil }
            return state.simTarget
        }

        private struct InternetEgressTarget: Equatable {
            let sim: ModemSIMTarget
            let sessionID: String
        }

        private var internetEgressTarget: InternetEgressTarget? {
            guard let target = trafficTarget, internetTraffic.connectedTarget == target,
                  let sessionID = internetTraffic.sessionID else { return nil }
            return .init(sim: target, sessionID: sessionID)
        }

        var body: some View {
            let target = trafficTarget
            let egressTarget = internetEgressTarget
            content(card)
                .task(id: target) {
                    if let target { await internetTraffic.observe(state, target: target) }
                }
                .task(id: egressTarget) {
                    internetEgress = nil
                    guard let egressTarget else { return }
                    let modemID = state.modemID
                    let info = try? await session.protectedRequest { api, token in
                        try await api.internetPublicInfo(modemID, token: token)
                    }
                    guard !Task.isCancelled, internetEgressTarget == egressTarget, let info else { return }
                    internetEgress = (egressTarget, info)
                }
        }

        private var card: InternetTrafficCard? {
            guard let target = trafficTarget, internetTraffic.connectedTarget == target else { return nil }
            let publicInfo = internetEgress?.target == internetEgressTarget ? internetEgress?.info : nil
            return InternetTrafficCard(traffic: internetTraffic, target: target, accent: .accentColor,
                                       showsEgress: true, publicInfo: publicInfo)
        }
    }
}
