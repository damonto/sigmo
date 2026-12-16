import SwiftUI

struct CommunicationWorkspace: View {
    private struct RefreshIdentity: Equatable {
        let search: String
        let missedOnly: Bool
        let accessRevision: Int
        let accessible: Bool
    }

    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.defaultMinListRowHeight) private var minimumRowHeight
    let modemID: String?
    @Binding private var callbackDial: CommunicationDialRequest?
    @State private var state: CommunicationState
    @State private var editor: ContactDraft?
    @State private var importing = false
    @State private var imported: ContactDraft?
    @State private var action: CommunicationAction?
    @State private var deleting: String?
    @State private var selectedCall: CallRecord?
    @State private var selectedContactID: String?
    @State private var isRefreshing = false
    @State private var presentedFailure: BackendFailure?

    private var session: BackendSession { state.session }
    private var section: CommunicationSection { state.section }
    private var needsLogin: Bool { session.authentication == .required && session.failure == nil }

    init(session: BackendSession, section: CommunicationSection, modemID: String? = nil,
         callbackDial: Binding<CommunicationDialRequest?> = .constant(nil)) {
        self.modemID = modemID
        _callbackDial = callbackDial
        _state = State(initialValue: CommunicationState(session: session, section: section))
    }

    var body: some View {
        Group {
            if needsLogin {
                SettingsAccessView(session: session) { EmptyView() }
                    .refreshable { await session.refresh(force: true) }
            } else {
                list
            }
        }
        .navigationTitle(section.title)
        // Keep the title fixed when pulling down on the list.
        .navigationBarTitleDisplayMode(.inline)
        .searchable(text: $state.search, placement: .navigationBarDrawer(displayMode: .always), prompt: dynamicTypeSize.isAccessibilitySize ? LocalizedStringKey("home.search") : section.searchPrompt)
        .minimizedSearchToolbar()
        .textInputAutocapitalization(.never)
        .autocorrectionDisabled()
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                composeButton.disabled(!session.canAccessDevices)
            }
        }
        .navigationDestination(item: $selectedContactID) { contactID in
            SigmoContactDetail(session: session, contactID: contactID, modemID: modemID)
        }
        .navigationDestination(item: $selectedCall) { record in
            CommunicationCallDetail(session: session, record: record,
                                    sourceLine: state.lines.first { $0.id == record.profileId })
        }
        .sheet(item: $editor) { draft in
            ContactEditView(session: session, draft: draft)
        }
        .sheet(isPresented: $importing, onDismiss: { editor = imported; imported = nil }) {
            SystemContactImport { imported = $0 }
        }
        .communicationActions($action, session: session, sent: { Task { await state.load() } })
        .detailErrorAlert($presentedFailure)
        .task(id: callbackDial?.id) { [request = callbackDial] in
            if let request { applyCallbackDial(request) }
        }
        .foregroundTask {
            if !session.canAccessDevices && !needsLogin { await session.refresh(force: true) }
        }
        .foregroundTask(id: refreshIdentity, debouncingSearch: state.search) {
            await state.load(automatic: true)
        }
        .task(id: refreshIdentity) {
            while !Task.isCancelled {
                do { try await Task.sleep(for: .seconds(15)) } catch { return }
                await state.load(automatic: true)
            }
        }
        .alert("communication.delete", isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }), presenting: deleting) { id in
            Button("communication.delete", role: .destructive) {
                Task {
                    if let failure = await state.delete(id), !Task.isCancelled {
                        presentedFailure = failure
                    }
                }
                deleting = nil
            }
            Button("common.cancel", role: .cancel) { }
        } message: { _ in
            Text(section == .messages ? LocalizedStringKey("communication.deleteThreadDescription") : LocalizedStringKey("communication.deleteCallDescription"))
        }
    }

    private var refreshIdentity: RefreshIdentity {
        RefreshIdentity(search: state.search, missedOnly: state.missedOnly,
                        accessRevision: session.accessRevision, accessible: session.canAccessDevices)
    }

    private var list: some View {
        List {
            if session.canAccessDevices {
                rows
            } else if !centersEmptyState {
                emptyContent.listRowSeparator(.hidden)
            }
        }
        .listStyle(.plain)
        .contactIndex(visible: showsContactIndex)
        .contentMargins(.top, 0, for: .scrollContent)
        .overlay {
            if centersEmptyState {
                emptyContent.allowsHitTesting(false)
            }
        }
        .scrollDismissesKeyboard(.interactively)
        .refreshable { await refresh() }
    }

    private var centersEmptyState: Bool {
        guard modemID == nil else { return false }
        if !session.canAccessDevices { return true }
        guard state.isEmpty else { return false }
        if section == .contacts { return true }
        return state.cursor.isEmpty && !state.lines.contains(where: \.hasAssignableHistory)
    }

    @ViewBuilder private var emptyContent: some View {
        let accessible = session.canAccessDevices
        let loading = accessible ? state.loading : session.isRefreshing && session.failure == nil
        if loading && !isRefreshing {
            ProgressView("communication.loading").frame(maxWidth: .infinity)
        } else if accessible && !state.search.isEmpty && state.failure == nil {
            ContentUnavailableView.search(text: state.search)
        } else {
            ContentUnavailableView(section.emptyTitle, systemImage: section.icon)
        }
    }

    private var showsContactIndex: Bool {
        guard #available(iOS 26.0, *) else { return false }
        return session.canAccessDevices && section == .contacts && !state.isEmpty
    }

    @ViewBuilder private var rows: some View {
        if section != .contacts {
            filters
                .padding(.bottom, 8)
                .frame(minHeight: minimumRowHeight, alignment: .top)
                .listRowInsets(EdgeInsets(top: 0, leading: 16, bottom: 0, trailing: 16))
                .listRowSeparator(.hidden)
            HistoryAssignmentSection(session: session, lines: state.lines) {
                await state.load(force: true)
            }
        }
        switch section {
        case .contacts:
            CommunicationContactRows(state: state, showsContactIndex: showsContactIndex, selectedContactID: $selectedContactID)
        case .messages:
            CommunicationMessageRows(state: state, deleting: $deleting)
        case .calls:
            CommunicationCallRows(state: state, deleting: $deleting, selectedCall: $selectedCall, action: $action)
        }
        if state.isEmpty && !centersEmptyState {
            emptyContent.listRowSeparator(.hidden)
        }
        if !state.cursor.isEmpty {
            Button("communication.more") { Task { await state.load(more: true) } }
                .frame(maxWidth: .infinity)
                .disabled(state.loading)
        }
    }

    private func refresh() async {
        guard !isRefreshing, !Task.isCancelled else { return }
        isRefreshing = true
        defer { isRefreshing = false }

        let failure: BackendFailure?
        if session.canAccessDevices {
            failure = await state.load(force: true)
        } else {
            await session.refresh(force: true)
            failure = session.failure
        }
        if let failure, !Task.isCancelled { presentedFailure = failure }
    }

    @ViewBuilder private var filters: some View {
        if section == .messages {
            Picker("messages.filter", selection: $state.unreadOnly) {
                Text("messages.all").tag(false)
                Text("messages.unread").tag(true)
            }
            .pickerStyle(.segmented)
            .accessibilityIdentifier("messages-unread-filter")
        } else if section == .calls {
            Picker("calls.filter", selection: $state.missedOnly) {
                Text("calls.all").tag(false)
                Text("calls.missed").tag(true)
            }
            .pickerStyle(.segmented)
            .accessibilityIdentifier("calls-filter")
        }
    }

    @ViewBuilder private var composeButton: some View {
        if section == .contacts {
            Menu {
                Button("communication.newContact", systemImage: "person.crop.circle.badge.plus") {
                    editor = ContactDraft(contact: SigmoContact())
                }
                Button("communication.import", systemImage: "person.crop.circle") { importing = true }
            } label: {
                Label("communication.contactOptions", systemImage: "plus")
            }
            .accessibilityIdentifier("modem-contact-actions")
        } else {
            Button {
                action = CommunicationAction(number: "", calling: section == .calls, modemID: modemID)
            } label: {
                Label(section == .calls ? LocalizedStringKey("communication.dial") : LocalizedStringKey("communication.newMessage"), systemImage: section == .calls ? "circle.grid.3x3.fill" : "square.and.pencil")
            }
        }
    }

    private func applyCallbackDial(_ request: CommunicationDialRequest) {
        guard !Task.isCancelled, section == .calls, request.id == callbackDial?.id,
              request.sessionID == session.incarnationID else { return }
        callbackDial = nil
        guard session.canAccessDevices else { return }
        action = CommunicationAction(number: request.number, calling: true, modemID: modemID)
    }
}

private extension View {
    @ViewBuilder
    func minimizedSearchToolbar() -> some View {
        if #available(iOS 26.0, *) {
            searchToolbarBehavior(.minimize)
        } else {
            self
        }
    }

    @ViewBuilder
    func contactIndex(visible: Bool) -> some View {
        if #available(iOS 26.0, *) {
            listSectionIndexVisibility(visible ? .visible : .hidden)
        } else {
            self
        }
    }
}

struct CommunicationCallDetail: View {
    let session: BackendSession
    let record: CallRecord
    var sourceLine: CommunicationLine?
    @State private var action: CommunicationAction?

    var body: some View {
        CallHistoryDetail(record: record, session: session, modemID: record.modemId ?? "",
                          lineTitle: "\(session.configuration.name) · \(record.lineLabel ?? sourceLine?.displayLabel ?? session.modems.first { $0.id == record.modemId }?.communicationLabel ?? detailText("common.unknown"))", region: sourceLine?.region,
                          canMessage: session.canAccessDevices && !record.number.isEmpty,
                          message: { action = CommunicationAction(number: record.number, preferredModemID: record.modemId) },
                          callback: { action = CommunicationAction(number: record.number, calling: true, preferredModemID: record.modemId) })
            .communicationActions($action, session: session)
    }
}

struct SaveContactNumberView: View {
    @Environment(CallsState.self) private var calls
    let session: BackendSession
    let number: String
    @State private var editor: ContactDraft?
    var body: some View {
        List {
            Button("communication.newContact", systemImage: "plus") { editor = ContactDraft(contact: SigmoContact(numbers: [ContactPhone(number: number)])) }
            Section("communication.addExisting") {
                ForEach(session.savedContacts) { contact in
                    Button(contact.displayName) {
                        var draft = contact
                        if !draft.numbers.contains(where: { $0.key == number || $0.number == number }) { draft.numbers.append(ContactPhone(number: number)) }
                        editor = ContactDraft(contact: draft)
                    }
                }
            }
        }.navigationTitle("communication.addContact")
            .sheet(item: $editor) { draft in ContactEditView(session: session, draft: draft) }
            .task { do { try await session.refreshContacts() } catch { /* The new-contact action remains available. */ } }
    }
}
