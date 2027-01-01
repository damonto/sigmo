import SwiftUI

struct ESIMStatusPage<Controls: View>: View {
    @Bindable var state: ESIMFlowState
    @Environment(\.dismiss) private var dismiss
    let restart: () -> Void
    @ViewBuilder let navigationControls: () -> Controls

    var body: some View {
        Group {
            if state.phase == .preview || state.phase == .completed {
                ESIMDownloadSummaryView(
                    profile: state.preview,
                    deviceName: state.detail.modem?.displayName ?? state.detail.modemID,
                    elementName: secureElementTitle(state.seID, elements: state.detail.elements),
                    eid: state.detail.elements.first { $0.id == state.seID }?.eid,
                    completed: state.phase == .completed
                )
                .safeAreaInset(edge: .top, spacing: 0) {
                    navigationControls().padding(.bottom, 8)
                }
            } else {
                ESIMSetupPage(symbol: statusHeading.symbol, title: statusHeading.title, description: statusHeading.description) {
                    if state.phase == .connecting || state.phase == .progress {
                        HStack(spacing: 12) {
                            ProgressView()
                            Text(stageLabel).foregroundStyle(.secondary)
                        }
                    }
                }
            }
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            if state.phase == .preview || state.phase == .completed || state.phase == .failed {
                VStack(spacing: 12) {
                    if state.notificationPending {
                        Text("detail.installationNotificationPending").font(.footnote).foregroundStyle(.secondary)
                    }
                    if state.recordNotSaved {
                        Text("esimRecords.notSaved").font(.footnote).foregroundStyle(.secondary)
                    }
                    if state.phase == .preview {
                        AsyncActionButton(id: "confirmESIMPreview", contentMaxWidth: .infinity, action: { await state.send(.init(type: .confirm, accept: true)) }) {
                            Text("detail.confirmDownload")
                        }.glassProminentButtonStyle().disabled(state.sending)
                    } else if state.phase == .completed {
                        Button { dismiss() } label: { Text("common.done").frame(maxWidth: .infinity) }
                            .glassProminentButtonStyle().accessibilityIdentifier("closeESIMFlow")
                    } else {
                        Button {
                            restart()
                        } label: { Text("detail.startAgain").frame(maxWidth: .infinity) }
                            .glassProminentButtonStyle()
                    }
                }
                .font(.body.weight(.semibold)).controlSize(.large).buttonBorderShape(.capsule)
                .padding(.horizontal, 38).padding(.top, 16).padding(.bottom, 8)
                .frame(maxWidth: 560).frame(maxWidth: .infinity)
            }
        }
    }

    private var statusHeading: (symbol: String?, title: String, description: String) {
        switch state.phase {
        case .connecting, .progress:
            ("antenna.radiowaves.left.and.right", "detail.setupProgress", detailText("detail.keepForeground"))
        default:
            ("exclamationmark.triangle", "detail.operationFailed", detailText("detail.reconcileHint"))
        }
    }

    private var stageLabel: String {
        guard let stage = state.stage, !stage.rawValue.isEmpty else { return detailText("detail.connecting") }
        return switch stage {
        case .authenticatingClient: detailText("detail.stageClient")
        case .authenticatingServer: detailText("detail.stageServer")
        case .installing: detailText("detail.stageInstalling")
        case .waitingAuthorization: detailText("peer.waitingAuthorization")
        case .waitingTransferApproval: detailText("peer.waitingTransfer")
        case .preparing: detailText("detail.stagePreparing")
        case .carrier: detailText("detail.stageCarrier")
        case .websheet: detailText("detail.stageWebsheet")
        case .downloading: detailText("detail.stageDownloading")
        case .enabling: detailText("detail.stageEnabling")
        case .deleting: detailText("detail.stageDeleting")
        case .completing: detailText("detail.stageCompleting")
        default: stage.rawValue
        }
    }
}
