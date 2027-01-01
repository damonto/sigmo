import SwiftUI

struct ModemDetailView: View {
    let session: BackendSession
    var initialConversationID: String?
    var callRequest: ModemDialRequest?
    var callRequestHandled: () -> Void
    let close: () -> Void
    @State private var selectedID: String

    private struct ScreenIdentity: Hashable {
        let session: ObjectIdentifier
        let modemID: String
    }

    init(session: BackendSession, modemID: String, initialConversationID: String? = nil,
         callRequest: ModemDialRequest? = nil, callRequestHandled: @escaping () -> Void = {},
         close: @escaping () -> Void) {
        self.session = session
        self.close = close
        self.initialConversationID = initialConversationID
        self.callRequest = callRequest
        self.callRequestHandled = callRequestHandled
        _selectedID = State(initialValue: modemID)
    }
    var body: some View {
        ModemDetailScreen(session: session, modemID: selectedID, initialConversationID: initialConversationID,
                          callRequest: callRequest, callRequestHandled: callRequestHandled,
                          close: close, selectModem: { selectedID = $0 })
            .id(ScreenIdentity(session: ObjectIdentifier(session), modemID: selectedID))
    }
}

enum DetailSheet {
    case pin, number, reminder, automation, sim
}

enum DetailTab {
    case overview, messages, calls, contacts
}

struct SlotChange: Identifiable {
    let id = UUID()
    let slot: SIMSlot
}

private struct ModemDetailScreen: View {
    let session: BackendSession
    let close: () -> Void
    let selectModem: (String) -> Void
    let callRequest: ModemDialRequest?
    let callRequestHandled: () -> Void
    @State private var state: ModemDetailState
    @State private var settings: ModemSettingsState
    @State private var sim: SIMApplicationState
    @State private var pinState: SIMPINState
    @State private var messages: MessagesState
    @State private var messageConversation: SMSConversation?
    @State private var composingMessage = false
    @State private var callHistory: CallHistoryState
    @State private var callRecord: CallRecord?
    @State private var dialpad: CallDialpadRequest?
    @State private var recordingsPresented = false
    let initialConversationID: String?
    @State private var sheet: DetailSheet?
    @State private var automationLine: SIMAutomationLine?
    @State private var confirmation: SIMSlot?
    @State private var pending: SlotChange?
    @State private var profileOperation: ESIMProfileOperation?
    @State private var presentedFailure: BackendFailure?
    @State private var installation = ESIMPresentation.idle
    @State private var pinDismissed = false
    @State private var refreshID = 0
    @State private var tab = DetailTab.overview
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass

    init(session: BackendSession, modemID: String, initialConversationID: String?,
         callRequest: ModemDialRequest?, callRequestHandled: @escaping () -> Void,
         close: @escaping () -> Void, selectModem: @escaping (String) -> Void) {
        self.session = session
        self.close = close
        self.selectModem = selectModem
        self.initialConversationID = initialConversationID
        self.callRequest = callRequest
        self.callRequestHandled = callRequestHandled
        _tab = State(initialValue: callRequest != nil ? .calls : initialConversationID == nil ? .overview : .messages)
        _dialpad = State(initialValue: callRequest.map { CallDialpadRequest(number: $0.number) })
        _state = State(initialValue: ModemDetailState(session: session, modemID: modemID))
        _settings = State(initialValue: ModemSettingsState(session: session, modemID: modemID))
        _sim = State(initialValue: SIMApplicationState(session: session, modemID: modemID))
        _pinState = State(initialValue: SIMPINState(session: session, modemID: modemID))
        _messages = State(initialValue: MessagesState(session: session, modemID: modemID))
        _callHistory = State(initialValue: CallHistoryState(session: session, modemID: modemID))
    }

    private var addingESIM: Bool { installation.active }

    private var overview: some View {
        ModemOverviewView(state: state, sim: sim, pinState: pinState, tab: tab, refreshID: refreshID,
                          addingESIM: addingESIM, preparingElementID: installation.preparing?.seID,
                          prepareFlow: prepareFlow, cancelPreparation: cancelPreparation, offerPIN: offerPIN,
                          sheet: $sheet, automationLine: $automationLine, confirmation: $confirmation,
                          pending: $pending, profileOperation: $profileOperation, presentedFailure: $presentedFailure)
    }

    private var tabs: some View {
        let unreadCount = session.unreadCounts[state.modemID] ?? 0
        return TabView(selection: $tab) {
            Tab("detail.tab.overview", systemImage: "simcard", value: DetailTab.overview) {
                tabContent(.overview) { overview }
            }
            Tab("detail.tab.messages", systemImage: "message", value: DetailTab.messages) {
                tabContent(.messages) {
                    MessagesView(state: messages, initialConversationID: initialConversationID, pushed: $messageConversation, composing: $composingMessage)
                        .searchable(text: $messages.search, placement: .navigationBarDrawer(displayMode: .always), prompt: "messages.search")
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .navigationDestination(item: $messageConversation) { conversation in
                            MessageThreadView(state: messages.thread(conversation), list: messages) { target in
                                if messageConversation?.id == conversation.id { messageConversation = target }
                            }.id(conversation.id)
                        }
                }
            }
            .badge(unreadCount)
            .accessibilityValue("messages.unreadCount \(unreadCount)", isEnabled: unreadCount > 0)
            Tab("detail.tab.calls", systemImage: "phone", value: DetailTab.calls) {
                tabContent(.calls) {
                    CallsView(state: callHistory, selected: $callRecord, dialpad: $dialpad,
                              recordingsPresented: $recordingsPresented)
                        .searchable(text: $callHistory.search, placement: .navigationBarDrawer(displayMode: .always), prompt: "calls.search")
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .navigationDestination(item: $callRecord) { record in
                            CallDetailView(record: record, history: callHistory)
                        }
                }
            }
            Tab("communication.contacts", systemImage: "person.crop.circle", value: DetailTab.contacts) {
                tabContent(.contacts) {
                    CommunicationWorkspace(session: session, section: .contacts, modemID: state.modemID)
                }
            }
        }
        // Keep native tabs at the bottom on iPad; each page restores its real size class.
        .environment(\.horizontalSizeClass, .compact)
    }
    private func tabContent<Content: View>(_ tab: DetailTab, @ViewBuilder content: () -> Content) -> some View {
        NavigationStack {
            content()
                .environment(\.horizontalSizeClass, horizontalSizeClass)
                .navigationTitle(state.modem?.displayName ?? detailText("devices.title"))
                .navigationBarTitleDisplayMode(.inline)
                .toolbarVisibility(.visible, for: .navigationBar)
                .toolbar {
                    ModemDetailToolbar(tab: tab, state: state, settings: settings, messages: messages,
                                       callHistory: callHistory, switching: pending != nil, close: close,
                                       selectModem: selectModem, composingMessage: $composingMessage,
                                       recordingsPresented: $recordingsPresented, dialpad: $dialpad)
                }
        }
    }
    private var presentedContent: some View {
        tabs
        .sheet(isPresented: Binding(get: { state.deletedHistoryProfileID != nil }, set: { if !$0 { state.deletedHistoryProfileID = nil } })) {
            if let id = state.deletedHistoryProfileID { HistoryAssignmentView(session: session, sourceID: id) }
        }
        // The list owns profile operations so dismissing their detail page does not cancel them.
        .task(id: profileOperation?.id) {
            guard let operation = profileOperation else { return }
            switch operation.kind {
            case .enable: _ = await state.enable(operation.profile)
            case .delete: _ = await state.delete(operation.profile)
            }
            guard profileOperation?.id == operation.id, !Task.isCancelled else { return }
            profileOperation = nil
            presentedFailure = state.failure ?? state.elementsFailure ?? state.profilesFailure
        }
        .task(id: pending?.id) {
            guard let change = pending else { return }
            _ = await state.switchSlot(change.slot.slot)
            guard pending?.id == change.id, !Task.isCancelled else { return }
            pending = nil
            presentedFailure = state.failure ?? state.elementsFailure ?? state.profilesFailure
        }
        .alert(
            "detail.switchSlot",
            isPresented: Binding(get: { confirmation != nil }, set: { if !$0 { confirmation = nil } }),
            presenting: confirmation
        ) { slot in
            Button("detail.confirm") {
                pending = SlotChange(slot: slot)
                confirmation = nil
            }
            .accessibilityIdentifier("confirmDetailAction")
            Button("common.cancel", role: .cancel) { confirmation = nil }
        } message: { slot in
            Text(String(format: detailText("detail.switchSlotMessage"), slot.slot, slot.operatorName))
        }
        .alert(
            "detail.discoveriesAvailable",
            isPresented: Binding(get: { installation.available != nil }, set: { shown in
                if !shown, installation.available != nil { installation = .idle }
            }),
            presenting: installation.available
        ) { available in
            Button("detail.download") { presentFlow(available, showDiscoveries: true) }
                .accessibilityIdentifier("showESIMDiscoveries")
            Button("detail.downloadLater", role: .cancel) { presentFlow(available, showDiscoveries: false) }
                .accessibilityIdentifier("skipESIMDiscoveries")
        } message: { _ in
            Text("detail.discoveriesAvailableMessage")
        }
        .sheet(isPresented: Binding(get: { sheet != nil }, set: { if !$0 { sheet = nil } }), onDismiss: { pinDismissed = state.needsSIMUnlock }) {
            NavigationStack {
                switch sheet {
                case .pin:
                    SIMUnlockView(session: session, modemID: state.modemID) { refreshID += 1 }
                case .number: DetailTextForm(state: state, kind: .number)
                case .reminder: DetailReminderForm(state: state, profile: nil)
                case .automation:
                    if let automationLine { SIMAutomationForm(state: state, line: automationLine) }
                case .sim: SIMApplicationView(state: sim)
                case nil: EmptyView()
                }
            }
            .presentationBackground(Color(uiColor: .systemGroupedBackground))
            .presentationDetents(sheet == .reminder || sheet == .automation ? [.large] : [.medium, .large])
            .presentationDragIndicator(.visible)
        }
        .sheet(item: Binding(get: { installation.presented }, set: { value in
            if value == nil, installation.presented != nil { installation = .idle }
        }), onDismiss: { refreshID += 1 }) { flow in
            ESIMFlowView(state: flow, showDiscoveries: installation.showDiscoveries)
                .presentationDetents([.large])
                .presentationDragIndicator(.hidden)
                .presentationBackground(Color(uiColor: .systemGroupedBackground))
        }
    }
    var body: some View {
        presentedContent
        .task(id: callRequest?.id) {
            guard let callRequest else { return }
            tab = .calls
            dialpad = CallDialpadRequest(number: callRequest.number)
            callRequestHandled()
        }
        .task(id: pinState.identity) { pinState.reset(); await pinState.load() }
        .onChange(of: sim.presented) { _, shown in
            if shown, sheet == nil, !addingESIM { sheet = .sim }
            if !shown, case .sim = sheet { sheet = nil }
        }
        .onChange(of: sim.failure) { _, failure in
            if sheet == nil, !addingESIM { presentedFailure = failure }
        }
        .onChange(of: sheet) { _, value in
            if value == nil, sim.presented, !addingESIM { sheet = .sim }
        }
        .onChange(of: state.simIdentity) { _, _ in
            cancelPreparation()
            if !state.loading, !state.busy { refreshID += 1 }
        }
        .onChange(of: state.needsSIMUnlock) { _, _ in updatePINPresentation() }
        .foregroundTask(id: state.modem?.switching) {
            if state.modem?.switching == true { await session.refreshWhileSwitching(state.modemID) }
        }
        .onChange(of: state.modem?.switching) { previous, current in
            if previous == true, current != true { refreshID += 1 }
        }
        .onChange(of: state.busy) { _, busy in
            if !busy { updatePINPresentation() }
        }
        .onChange(of: session.accessRevision) { _, _ in clear() }
        .onChange(of: session.canAccessDevices) { _, value in if !value { clear() } }
        .onChange(of: tab) { _, value in
            if value != .overview { cancelPreparation() }
        }
        .onDisappear { pending = nil; profileOperation = nil; cancelPreparation(); sim.stop() }
    }

    private func offerPIN() {
        if state.needsSIMUnlock, !pinDismissed, sheet == nil, !addingESIM { sheet = .pin }
    }
    private func prepareFlow(seID: String) async {
        guard state.canInstall, !addingESIM else { return }
        let simIdentity = state.simIdentity
        let prepared = ESIMFlowState(detail: state, seID: seID)
        installation = .preparing(prepared)
        defer {
            if installation.preparing?.id == prepared.id { installation = .idle }
        }
        await prepared.discover()
        guard installation.preparing?.id == prepared.id, !Task.isCancelled,
              tab == .overview,
              session.canAccessDevices, state.canInstall, prepared.validSE,
              state.simIdentity == simIdentity else { return }
        if let discoveries = prepared.discoveries, !discoveries.isEmpty {
            installation = .discoveries(prepared)
        } else {
            presentFlow(prepared, showDiscoveries: false)
        }
    }
    private func presentFlow(_ prepared: ESIMFlowState, showDiscoveries: Bool) {
        installation = .presenting(prepared, showDiscoveries: showDiscoveries)
    }

    private func cancelPreparation() { installation.cancelPreparation() }

    private func updatePINPresentation() {
        if state.needsSIMUnlock {
            offerPIN()
            return
        }
        pinDismissed = false
        // The form owns the unlock task; closing it early cancels the remaining refresh.
        if !state.busy, sheet == .pin { sheet = nil }
    }
    private func clear() {
        cancelPreparation()
        pinState.reset(); installation.presented?.interrupt(); installation = .idle; sheet = nil; pending = nil; profileOperation = nil; confirmation = nil; presentedFailure = nil
        state.clear(); settings.clear(); sim.stop()
        if session.authentication == .required {
            messages.clear()
            messageConversation = nil
            composingMessage = false
        }
    }
}
