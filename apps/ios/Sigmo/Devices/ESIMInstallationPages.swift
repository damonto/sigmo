import SwiftUI

struct ESIMMethodSelection: View {
    @Bindable var state: ESIMFlowState
    @ScaledMetric(relativeTo: .title3) private var methodIconWidth = 28.0
    let scan: () -> Void

    var body: some View {
        ESIMSetupPage(title: "detail.setupHeading", description: detailText("detail.setupDescription")) {
            ESIMSetupGroup {
                if state.detail.session.isDemo {
                    Button {
                        state.input = LPAInput(smdp: "smdp.demo.invalid", activationCode: "DEMO")
                        state.startDownload()
                    } label: { methodLabel("demo.useActivation", symbol: "play.rectangle") }
                    .accessibilityIdentifier("demoActivationCode")
                    Divider().padding(.leading, methodIconWidth + 12)
                }
                if state.detail.canTransfer {
                    Button { state.showRemoteAddress() } label: {
                        methodLabel("peer.entry", symbol: "network")
                    }.accessibilityIdentifier("transferFromSigmo")
                    Divider().padding(.leading, methodIconWidth + 12)
                    AsyncActionButton(id: "transferESIM", action: { await state.loadSources() }) {
                        methodLabel("detail.transfer", symbol: "iphone.gen3.radiowaves.left.and.right")
                    }
                    Divider().padding(.leading, methodIconWidth + 12)
                }
                Button { scan() } label: { methodLabel("detail.scan", symbol: "qrcode") }
                    .accessibilityIdentifier("scanESIM")
            }.disabled(!state.validSE || state.busy)
        }
    }

    private func methodLabel(_ title: String, symbol: String) -> some View {
        HStack(spacing: 12) {
            Image(systemName: symbol).font(.title3).foregroundStyle(.tint).frame(width: methodIconWidth)
            Text(detailText(title)).fontWeight(.semibold).foregroundStyle(.primary)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
            Image(systemName: "chevron.right").font(.caption.weight(.semibold)).foregroundStyle(.tertiary)
        }.padding(.vertical, 16).contentShape(Rectangle())
    }
}

struct ESIMManualEntry: View {
    @Bindable var state: ESIMFlowState
    private enum ManualField { case address, activation, confirmation }
    @FocusState private var manualField: ManualField?

    var body: some View {
        ESIMSetupPage(title: "detail.enterActivationCode", description: detailText("detail.setupManualHint")) {
            ESIMSetupGroup {
                TextField("detail.smdp", text: $state.input.smdp)
                    .focused($manualField, equals: .address)
                    .submitLabel(.next).padding(.vertical, 16)
                    .accessibilityIdentifier("smdpInput")
                    .onSubmit { state.applyLPA(); manualField = .activation }
                    .onChange(of: state.input.smdp) { old, value in
                        if value.count - old.count > 1 { state.applyLPA() }
                    }
                Divider()
                TextField("detail.activationCode", text: $state.input.activationCode)
                    .focused($manualField, equals: .activation)
                    .submitLabel(.next).padding(.vertical, 16)
                    .onSubmit { manualField = .confirmation }
                    .accessibilityIdentifier("activationCodeInput")
                Divider()
                SecureField("detail.confirmationCode", text: $state.input.confirmationCode)
                    .focused($manualField, equals: .confirmation)
                    .submitLabel(.done).padding(.vertical, 16)
                    .onSubmit { state.startDownload() }
                    .accessibilityHint(Text("detail.setupConfirmationOptional"))
                    .accessibilityIdentifier("setupConfirmationInput")
            }
            if state.input.confirmationRequired { Text("detail.confirmationRequired").foregroundStyle(.secondary) }
        }
        .textInputAutocapitalization(.never).autocorrectionDisabled()
        .task { manualField = state.input.confirmationRequired ? .confirmation : .address }
    }
}

struct ESIMDiscoverySelection: View {
    @Bindable var state: ESIMFlowState
    @Binding var selectedDiscovery: ESIMDiscovery?

    var body: some View {
        ESIMSetupPage(title: "detail.discoveries", description: detailText("detail.selectDownload")) {
            ESIMSetupGroup {
                ForEach(state.discoveries ?? []) { discovery in
                    if discovery.id != state.discoveries?.first?.id { Divider() }
                    Button { selectedDiscovery = discovery } label: {
                        HStack(spacing: 12) {
                            Image(systemName: "simcard").foregroundStyle(.tint)
                            Text(discovery.address).frame(maxWidth: .infinity, alignment: .leading)
                            if selectedDiscovery?.id == discovery.id {
                                Image(systemName: "checkmark").foregroundStyle(.tint)
                            }
                        }.foregroundStyle(.primary).padding(.vertical, 16).contentShape(Rectangle())
                    }
                    .accessibilityIdentifier("discoveredESIM-" + discovery.id)
                    .accessibilityAddTraits(selectedDiscovery?.id == discovery.id ? .isSelected : [])
                }
            }
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            Button {
                guard let selectedDiscovery else { return }
                state.selectDiscovery(selectedDiscovery)
                state.startDownload()
            } label: {
                Text("detail.download").frame(maxWidth: .infinity)
            }
            .glassProminentButtonStyle().controlSize(.large).buttonBorderShape(.capsule)
            .disabled(selectedDiscovery == nil || state.busy || !state.validSE)
            .accessibilityIdentifier("downloadDiscoveredESIM")
            .padding(.horizontal, 38).padding(.top, 16).padding(.bottom, 8)
            .frame(maxWidth: 560).frame(maxWidth: .infinity)
        }
    }
}
