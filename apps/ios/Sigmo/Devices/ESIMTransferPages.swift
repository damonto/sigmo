import SwiftUI

struct ESIMRemoteAddressPage: View {
    @Bindable var state: ESIMFlowState

    var body: some View {
        ESIMSetupPage(title: "peer.entry", description: detailText("peer.address")) {
            ESIMSetupGroup {
                URLTextField(title: "peer.address", text: $state.remoteAddress, id: "peerAddress")
                    .padding(.vertical, 16)
            }
            Button { state.connectRemote() } label: { Text("peer.request").frame(maxWidth: .infinity) }
                .glassProminentButtonStyle().controlSize(.large).buttonBorderShape(.capsule)
                .disabled(!state.validSE || state.remoteAddress.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                .accessibilityIdentifier("requestPeerTransfer")
        }
    }
}

struct ESIMSourceList: View {
    @Bindable var state: ESIMFlowState

    var body: some View {
        ESIMSetupPage(title: "detail.transfer", description: detailText("detail.transferSourceHint")) {
            ESIMSetupGroup {
                if state.sources.isEmpty, !state.busy { Text("detail.noSources").padding(.vertical, 16) }
                ForEach(state.sources, id: \.key) { source in
                    if source.key != state.sources.first?.key { Divider().padding(.leading, 40) }
                    Button {
                        state.selectSource(source)
                    } label: {
                        HStack(spacing: 12) {
                            Image(systemName: source.type == .modem ? "iphone.gen3" : "simcard")
                                .font(.title3).foregroundStyle(.tint).frame(width: 28)
                            VStack(alignment: .leading, spacing: 4) {
                                Text(source.name)
                                if let detail = source.detail { Text(detail).font(.caption).foregroundStyle(.secondary) }
                            }.frame(maxWidth: .infinity, alignment: .leading)
                            Image(systemName: "chevron.right").font(.caption.weight(.semibold)).foregroundStyle(.tertiary)
                        }.foregroundStyle(.primary).padding(.vertical, 16).contentShape(Rectangle())
                    }.accessibilityIdentifier("transferSource-" + source.key)
                    .disabled(source.type == .clientCCID && source.cardPresent != true)
                }
            }
        }
        .disabled(state.busy)
    }
}

struct ESIMProfileList: View {
    @Bindable var state: ESIMFlowState

    var body: some View {
        ESIMSetupPage(title: "detail.selectTransferProfile", description: state.source?.name ?? "") {
            if state.source?.requiresSourceImei == true {
                ESIMSetupGroup {
                    TextField("detail.sourceIMEI", text: $state.sourceIMEI).keyboardType(.numberPad)
                        .padding(.vertical, 16).disabled(state.busy)
                }
            }
            TransferProfilePicker(
                profiles: state.profiles,
                selectedID: state.selectedProfile?.id,
                isLoading: state.busy,
                showsEmptyState: state.failure == nil,
                select: state.selectProfile
            )
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            Button { state.startTransfer() } label: {
                Text("detail.setupContinue").frame(maxWidth: .infinity)
            }
            .glassProminentButtonStyle().controlSize(.large).buttonBorderShape(.capsule)
            .disabled(!state.canTransfer || state.busy)
            .accessibilityIdentifier("startESIMTransfer")
            .padding(.horizontal, 38).padding(.top, 16).padding(.bottom, 8)
            .frame(maxWidth: 560).frame(maxWidth: .infinity)
        }
        .task(id: state.sourceIMEI) {
            if state.source?.requiresSourceImei == true {
                do { try await Task.sleep(for: .milliseconds(500)) }
                catch { return }
            }
            guard !Task.isCancelled else { return }
            await state.loadProfiles()
        }
    }
}

struct TransferProfilePicker: View {
    let profiles: [TransferProfile]
    let selectedID: String?
    let isLoading: Bool
    let showsEmptyState: Bool
    let select: (TransferProfile) -> Void

    var body: some View {
        ESIMSetupGroup {
            if profiles.isEmpty, isLoading {
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(0..<3) { index in
                        row(for: nil, showsDivider: index > 0)
                    }
                }
                .detailSkeleton("detail.loadingProfiles")
                .accessibilityIdentifier("profileLoading")
            } else if profiles.isEmpty, showsEmptyState {
                Text("detail.noTransferProfiles")
                    .foregroundStyle(.secondary)
                    .padding(.vertical, 16)
            } else {
                ForEach(profiles) { profile in
                    row(for: profile, showsDivider: profile.id != profiles.first?.id)
                }
            }
        }
    }

    @ViewBuilder
    private func row(for profile: TransferProfile?, showsDivider: Bool) -> some View {
        let selected = profile.map { $0.id == selectedID } ?? false
        let label = HStack {
            ProfileAvatar(icon: profile?.icon, region: profile?.regionCode)
            VStack(alignment: .leading, spacing: 4) {
                Text(profile?.name ?? "Example Mobile")
                    .lineLimit(profile == nil ? 1 : nil)
                Text(profile?.iccid ?? "8986000000000000000")
                    .font(.caption.monospaced())
                    .foregroundStyle(.secondary)
                if let profile, !profile.supported, let reason = profile.unsupportedReason {
                    Text(reason).font(.caption).foregroundStyle(.secondary)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            if selected {
                Image(systemName: "checkmark")
                    .foregroundStyle(.tint)
                    .accessibilityHidden(true)
            }
        }
        .foregroundStyle(.primary)
        .padding(.vertical, 16)
        .contentShape(Rectangle())

        if showsDivider { Divider().padding(.leading, 44) }
        if let profile {
            Button { select(profile) } label: { label }
                .disabled(!profile.supported || isLoading)
                .accessibilityIdentifier("transferProfile-" + profile.id)
                .accessibilityAddTraits(selected ? .isSelected : [])
        } else {
            label
        }
    }
}
