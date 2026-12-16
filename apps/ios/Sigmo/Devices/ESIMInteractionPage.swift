import SwiftUI

struct ESIMInteractionPage: View {
    @Bindable var state: ESIMFlowState

    var body: some View {
        switch state.phase {
        case .confirmation:
            ESIMSetupPage(title: "detail.confirmationCode", description: detailText("detail.confirmationHint")) {
                ESIMSetupGroup {
                    SecureField("detail.confirmationCode", text: $state.confirmation)
                        .padding(.vertical, 16)
                        .accessibilityIdentifier("downloadConfirmation")
                }
            }.safeAreaInset(edge: .bottom, spacing: 0) { promptActions }
        case .userInput:
            if let prompt = state.prompt {
                ESIMSetupPage(title: "detail.transfer", description: prompt.text) {
                    if prompt.freeText {
                        ESIMSetupGroup {
                            TextField(prompt.freeTextHint ?? detailText("detail.response"), text: $state.response)
                                .padding(.vertical, 16)
                        }.disabled(state.sending)
                    }
                }.safeAreaInset(edge: .bottom, spacing: 0) { promptActions }
            }
        case .sourceDeletion:
            ESIMSetupPage(title: "detail.transfer", description: state.deletionICCID) { EmptyView() }
        default: EmptyView()
        }
    }

    @ViewBuilder private var promptActions: some View {
        if state.phase == .confirmation {
            AsyncActionButton(id: "confirmESIMCode", contentMaxWidth: .infinity, action: {
                await state.send(.init(type: "confirmation_code", code: state.confirmation.trimmingCharacters(in: .whitespacesAndNewlines)))
            }) {
                Text("detail.confirm")
            }
            .glassProminentButtonStyle().controlSize(.large).buttonBorderShape(.capsule)
            .disabled(state.confirmation.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || state.sending)
            .padding(.horizontal, 38).padding(.top, 16).padding(.bottom, 8)
            .frame(maxWidth: 560).frame(maxWidth: .infinity)
        } else if state.phase == .userInput, let prompt = state.prompt {
            VStack(spacing: 12) {
                AsyncActionButton(contentMaxWidth: .infinity, action: {
                    await state.send(.init(type: "user_input", accept: true, response: state.response))
                }) {
                    Text(detailText(prompt.acceptLabel ?? "detail.confirm"))
                }.glassProminentButtonStyle()
                AsyncActionButton(contentMaxWidth: .infinity, action: {
                    await state.send(.init(type: "user_input", accept: false, response: ""))
                }) {
                    Text(detailText(prompt.rejectLabel ?? "common.cancel"))
                }
                .glassButtonStyle()
            }
            .controlSize(.large).buttonBorderShape(.capsule).disabled(state.sending)
            .padding(.horizontal, 38).padding(.top, 16).padding(.bottom, 8)
            .frame(maxWidth: 560).frame(maxWidth: .infinity)
        }
    }
}
