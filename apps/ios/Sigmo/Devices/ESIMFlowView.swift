import SwiftUI

struct ESIMFlowView: View {
    @Bindable var state: ESIMFlowState
    private enum SetupPage { case methods, manual, scanner, discoveries }
    @State private var setupPath: [SetupPage]
    private var setupPage: SetupPage { setupPath.last ?? .methods }
    @State private var selectedDiscovery: ESIMDiscovery?
    @State private var presentedFailure: BackendFailure?
    @State private var closing = false
    @State private var sourceDeletionPresented = false
    private struct SourceDeletionReply: Identifiable {
        let id: UUID
        let accepted: Bool
    }

    @State private var sourceDeletionReply: SourceDeletionReply?
    private struct PendingCallback: Identifiable {
        let id = UUID()
        let stepID: UUID
        let value: CarrierCallbackDelivery
    }

    @State private var callback: PendingCallback?
    @Environment(\.dismiss) private var dismiss
    @Environment(\.scenePhase) private var scenePhase

    init(state: ESIMFlowState, showDiscoveries: Bool = false) {
        self.state = state
        _setupPath = State(initialValue: showDiscoveries ? [.discoveries] : [])
        _selectedDiscovery = State(initialValue: showDiscoveries && state.discoveries?.count == 1 ? state.discoveries?.first : nil)
    }

    var body: some View {
        page
        .disabled(closing)
        .background(Color(uiColor: .systemGroupedBackground))
        .overlay(alignment: .top) {
            if state.phase != .preview && state.phase != .completed {
                navigationControls
            }
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            if state.detail.session.isDemo {
                Text("demo.simulatedSIM").font(.footnote).foregroundStyle(.secondary)
                    .padding(8).frame(maxWidth: .infinity).background(.bar)
            }
        }
        .interactiveDismissDisabled()
        .detailErrorAlert($presentedFailure)
        .alert("detail.sourceDeletion", isPresented: $sourceDeletionPresented, presenting: state.stepID) { step in
            Button("common.delete", role: .destructive) { sourceDeletionReply = SourceDeletionReply(id: step, accepted: true) }
            Button("common.cancel", role: .cancel) { sourceDeletionReply = SourceDeletionReply(id: step, accepted: false) }
        } message: { _ in
            Text(String(format: detailText("detail.sourceDeletionMessage"), state.deletionICCID))
        }
        .onChange(of: state.failure) { _, failure in
            if !closing { presentedFailure = failure }
        }
        .onChange(of: state.ccidError) { _, message in
            if let message { presentedFailure = BackendFailure(code: "ccid", message: message) }
        }
        .onChange(of: state.stepID) { _, _ in sourceDeletionPresented = state.phase == .sourceDeletion }
        .task(id: sourceDeletionReply?.id) {
            guard let sourceDeletionReply, sourceDeletionReply.id == state.stepID, state.phase == .sourceDeletion else { return }
            await state.send(.init(type: "source_deletion", accept: sourceDeletionReply.accepted))
            guard self.sourceDeletionReply?.id == sourceDeletionReply.id, !Task.isCancelled else { return }
            self.sourceDeletionReply = nil
        }
        .task(id: state.runID) { await state.run() }
        .task(id: closing) {
            guard closing else { return }
            await state.cancel()
            guard !Task.isCancelled else { return }
            dismiss()
        }
        .task { presentedFailure = state.failure }
        .task(id: callback?.id) {
            guard let callback, callback.stepID == state.stepID else { return }
            await state.completeWebsheet(callback.value.callback, delivery: callback.value.status)
            guard self.callback?.id == callback.id, !Task.isCancelled else { return }
            self.callback = nil
        }
        .onChange(of: scenePhase) { _, phase in
            if phase == .background {
                if setupPage == .scanner { showManualFromScanner() }
            }
        }
        .onChange(of: state.detail.session.accessRevision) { _, _ in
            closing = false
            callback = nil
            sourceDeletionReply = nil
            state.interrupt()
            dismiss()
        }
        .onDisappear {
            closing = false
            callback = nil
            sourceDeletionReply = nil
            state.interrupt()
        }
    }

    private var navigationControls: some View {
        HStack {
            if canGoBack {
                AsyncActionButton(id: "backESIMSetup", progressPlacement: .replacingLabel, action: { await goBack() }) {
                    Label("detail.back", systemImage: "chevron.left")
                        .font(.system(size: 17, weight: .semibold))
                        .labelStyle(.iconOnly).frame(width: 20, height: 20)
                }
                .buttonBorderShape(.circle).disabled(state.busy)
            } else {
                LoadingButton(isWorking: closing, progressPlacement: .replacingLabel) {
                    if state.phase == .completed {
                        dismiss()
                    } else if state.phase == .form {
                        // Setup has not changed the device. Its parent reloads after dismissal.
                        state.interrupt()
                        dismiss()
                    } else {
                        closing = true
                    }
                } label: {
                    Label(state.phase == .completed ? "common.dismiss" : "common.cancel", systemImage: "xmark")
                        .font(.system(size: 17, weight: .semibold))
                        .labelStyle(.iconOnly).frame(width: 20, height: 20)
                }
                .buttonBorderShape(.circle)
                .accessibilityIdentifier(state.phase == .completed ? "closeCompletedESIM" : "closeESIMFlow")
            }
            Spacer(minLength: 16)
            if state.phase == .form, setupPage == .manual {
                Button("detail.next") { state.startDownload() }
                    .buttonBorderShape(.capsule)
                    .disabled(!state.canStart)
                    .accessibilityIdentifier("startESIMDownload")
            }
        }
        .font(.body.weight(.semibold))
        // Overlay navigation must stay compact when page content uses accessibility sizes.
        .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
        .glassProminentButtonStyle().controlSize(.large)
        .tint(Color(uiColor: .tertiarySystemGroupedBackground))
        .foregroundStyle(.primary)
        .padding(.horizontal, 16).padding(.top, 16)
    }

    @ViewBuilder private var page: some View {
        switch state.phase {
        case .form:
            setup
        case .remoteAddress:
            ESIMRemoteAddressPage(state: state)
        case .websheet:
            carrierPage
        case .connecting, .progress, .preview, .completed, .failed:
            ESIMStatusPage(state: state, restart: {
                state.backToForm()
                setupPath = []
                selectedDiscovery = nil
            }) { navigationControls }
        case .sources:
            ESIMSourceList(state: state)
        case .profiles:
            ESIMProfileList(state: state)
        case .confirmation, .userInput, .sourceDeletion:
            ESIMInteractionPage(state: state)
        case .cancelled:
            ProgressView()
        }
    }

    @ViewBuilder private var carrierPage: some View {
        if let url = state.websheetURL {
            let step = state.stepID
            let access = state.detail.session.accessRevision
            CarrierWebsheetView(
                url: url,
                callback: {
                    guard state.stepID == step, state.detail.session.accessRevision == access else { return }
                    callback = PendingCallback(stepID: step, value: $0)
                },
                failure: {
                    guard state.stepID == step, state.detail.session.accessRevision == access else { return }
                    presentedFailure = $0
                    if $0.isLocalAuthenticationFailure {
                        do { try state.detail.session.removeCredentials() }
                        catch { presentedFailure = .wrapping(error) }
                    }
                },
                session: state.detail.session
            )
            .id(step)
            .padding(.top, 76)
        } else {
            ProgressView()
        }
    }

    private var canGoBack: Bool {
        (state.phase == .form && !setupPath.isEmpty) || state.phase == .remoteAddress || state.phase == .sources || state.phase == .profiles
    }
    private func goBack() async {
        switch state.phase {
        case .form: if !setupPath.isEmpty { setupPath.removeLast() }
        case .remoteAddress, .sources: state.backToForm()
        case .profiles:
            await state.loadSources()
        default: break
        }
    }
    private func showManualFromScanner() {
        if setupPath.last == .scanner { setupPath.removeLast() }
        if setupPath.last != .manual { setupPath.append(.manual) }
    }

    @ViewBuilder private var setup: some View {
        switch setupPage {
        case .methods: ESIMMethodSelection(state: state) { setupPath.append(.scanner) }
        case .manual: ESIMManualEntry(state: state)
        case .discoveries: ESIMDiscoverySelection(state: state, selectedDiscovery: $selectedDiscovery)
        case .scanner:
            ESIMScannerView(
                scanned: {
                    state.input = $0
                    if state.canStart {
                        state.startDownload()
                    } else {
                        setupPath.append(.manual)
                    }
                },
                enterManually: { setupPath.append(.manual) }
            )
        }
    }
}
