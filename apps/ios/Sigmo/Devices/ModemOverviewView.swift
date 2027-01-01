import SwiftUI

struct ModemOverviewView: View {
    let state: ModemDetailState
    let sim: SIMApplicationState
    let pinState: SIMPINState
    let tab: DetailTab
    let refreshID: Int
    let addingESIM: Bool
    let preparingElementID: String?
    let prepareFlow: (String) async -> Void
    let cancelPreparation: () -> Void
    let offerPIN: () -> Void
    @Binding var sheet: DetailSheet?
    @Binding var automationLine: SIMAutomationLine?
    @Binding var confirmation: SIMSlot?
    @Binding var pending: SlotChange?
    @Binding var profileOperation: ESIMProfileOperation?
    @Binding var presentedFailure: BackendFailure?
    @State private var selectedProfileID: String?
    private var session: BackendSession { state.session }
    @State private var loadedRefreshID = -1
    @State private var networkCardHeight: CGFloat = 0
    @State private var networkCardScrolled = false
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass

    private struct RefreshIdentity: Equatable {
        let accessRevision: Int
        let refreshID: Int
        let tab: DetailTab
    }

    private struct SIMObservationIdentity: Equatable {
        let refresh: RefreshIdentity
        let suspended: Bool
        let canAccessDevices: Bool
        let sim: ModemSIMIdentity?
        let installing: Bool
    }

    private var refreshIdentity: RefreshIdentity {
        RefreshIdentity(
            accessRevision: session.accessRevision,
            refreshID: refreshID,
            tab: tab
        )
    }

    private var simObservationIdentity: SIMObservationIdentity {
        SIMObservationIdentity(
            refresh: refreshIdentity,
            suspended: sim.observationSuspended || state.modem?.switching == true,
            canAccessDevices: session.canAccessDevices,
            sim: state.simIdentity,
            installing: addingESIM
        )
    }

    private var isPhysicalSIM: Bool { state.modem?.simKind == .physical }
    private var showsNetworkBar: Bool { !state.needsSIMUnlock && (state.esim || isPhysicalSIM) }

    var body: some View {
        ModemNetworkOverview.Traffic(state: state, tab: tab) { card in
            overviewList(traffic: card)
        }
        // Multiple profile buttons share a list row, so the overview owns their destination.
        .navigationDestination(item: $selectedProfileID) { profileID in
            ESIMProfileActionsView(state: state, profileID: profileID) { profileOperation = $0 }
        }
    }

    private func overviewList(traffic: InternetTrafficCard?) -> some View {
        List {
            if let modem = state.modem {
                if modem.switching == true {
                    Label("modem.switchingSIM", systemImage: "simcard")
                }
                if state.needsSIMUnlock {
                    Section {
                        Label("detail.simLocked", systemImage: "lock")
                        Button("detail.unlock") { sheet = .pin }
                    }
                }
                if showsNetworkBar || traffic != nil || state.esim {
                    Section {
                        if showsNetworkBar {
                            network(.card, modem)
                                .modifier(ModemOverviewCardRow())
                        }
                        if let traffic {
                            traffic
                                .modifier(ModemOverviewCardSurface())
                                .modifier(ModemOverviewCardRow())
                        }
                        if state.esim {
                            ESIMProfilesSection(
                                state: state,
                                accent: .accentColor,
                                operation: profileOperation,
                                isAddingESIM: addingESIM,
                                preparingElementID: preparingElementID,
                                selectProfile: { selectedProfileID = $0 },
                                addESIM: { await prepareFlow($0) }
                            )
                        }
                    }
                }
                if isPhysicalSIM {
                    physicalActions(modem)
                        .disabled(state.loading || state.busy)
                } else if !state.esim {
                    if !state.needsSIMUnlock { network(.slot, modem) }
                    ModemInfoSections(modem: modem, elements: [], capabilities: session.capabilities ?? [])
                }
            } else if state.loading {
                Section("modem.device") {
                    ForEach(["modem.id", "configuration.name", "modem.carrier"], id: \.self) { title in
                        DetailValue(title: title, value: "Example Mobile")
                    }
                }.detailSkeleton("detail.loadingInformation")
            } else {
                ContentUnavailableView("devices.unavailable", systemImage: "simcard", description: Text(session.canAccessDevices ? "devices.removed" : "devices.accessRequired"))
            }
        }
        .listStyle(.insetGrouped)
        .listSectionSpacing(isPhysicalSIM ? .custom(16) : .default)
        .scrollContentBackground(.hidden)
        .background(Color(uiColor: isPhysicalSIM ? .systemGroupedBackground : .systemBackground))
        .environment(\.defaultMinListRowHeight, 44)
        .environment(\.horizontalSizeClass, horizontalSizeClass)
        .labelStyle(.titleAndIcon)
        .contentMargins(.top, showsNetworkBar ? 8 : nil, for: .scrollContent)
        // Observe the list because it can recycle the card before reporting it offscreen.
        .onScrollGeometryChange(for: Bool.self) { geometry in
            let distanceFromTop = geometry.contentOffset.y + geometry.contentInsets.top
            return showsNetworkBar && networkCardHeight > 0 && distanceFromTop > networkCardHeight * 0.9
        } action: { _, scrolled in
            networkCardScrolled = scrolled
        }
        .onChange(of: showsNetworkBar) { _, shows in
            if !shows { networkCardScrolled = false }
        }
        // Overlay the scrolled list so switching presentations never changes its top inset.
        .overlay(alignment: .top) {
            if showsNetworkBar, networkCardScrolled, let modem = state.modem {
                network(.compact, modem)
            }
        }
        .refreshable { await reload() }
        .detailErrorAlert($presentedFailure)
        .foregroundTask(id: refreshIdentity) {
            guard tab == .overview else { return }
            await reload(force: loadedRefreshID != refreshID)
            if !Task.isCancelled { loadedRefreshID = refreshID }
            offerPIN()
        }
        .task(id: simObservationIdentity) {
            guard !simObservationIdentity.suspended, tab == .overview, !addingESIM, state.modem != nil else { sim.stop(); return }
            await sim.observe()
        }
        .onChange(of: session.accessRevision) { _, _ in selectedProfileID = nil }
        .onChange(of: session.canAccessDevices) { _, value in if !value { selectedProfileID = nil } }
        .onDisappear { pending = nil; cancelPreparation(); sim.stop() }
    }

    private func network(_ mode: ModemNetworkOverview.Mode, _ modem: Modem) -> some View {
        ModemNetworkOverview(mode: mode, state: state, modem: modem, switching: pending != nil || modem.switching == true,
                             addingESIM: addingESIM, networkCardScrolled: networkCardScrolled,
                             networkCardHeight: $networkCardHeight, confirmation: $confirmation)
    }

    @ViewBuilder private func physicalActions(_ modem: Modem) -> some View {
        Section {
            DetailEditRow(
                title: "modem.number",
                value: PhoneNumberDisplay.format(modem.number)
            ) { sheet = .number }
        }
        .disabled(state.needsSIMUnlock || modem.sim.identifier.isEmpty)
        LineConnectionSection(state: state, profileID: nil)
            .disabled(modem.sim.identifier.isEmpty)
        if !modem.sim.identifier.isEmpty {
            Section("detail.reminder") {
                ReminderRow(reminder: modem.sim.reminder) { sheet = .reminder }
            }
            Section("automation.title") {
                SIMAutomationRow(summary: state.automationSummary(profileID: modem.sim.identifier)) {
                    automationLine = SIMAutomationLine(
                        profileID: modem.sim.identifier, modemID: state.modemID, label: modem.sim.operatorName
                    )
                    sheet = .automation
                }
                .accessibilityIdentifier("physicalSIMAutomations")
            }
        }
        if pinState.available || sim.available {
            Section {
                if pinState.available {
                    NavigationLink("simPin.title") { SIMPINView(state: pinState) }
                        .accessibilityIdentifier("physicalSIMPIN")
                }
                if sim.available {
                    DetailEditRow(title: "detail.simApplication") { sim.open(); sheet = .sim }
                }
            }
            .disabled(state.needsSIMUnlock)
        }
    }

    private func reload(force: Bool = true) async {
        await state.load(force: force)
        guard !Task.isCancelled else { return }
        presentedFailure = session.failure ?? state.failure ?? state.elementsFailure ?? state.profilesFailure
    }
}
