import SwiftUI

struct ModemDetailToolbar: ToolbarContent {
    let tab: DetailTab
    let state: ModemDetailState
    let settings: ModemSettingsState
    let messages: MessagesState
    let callHistory: CallHistoryState
    let switching: Bool
    let close: () -> Void
    let selectModem: (String) -> Void
    @Binding var composingMessage: Bool
    @Binding var recordingsPresented: Bool
    @Binding var dialpad: CallDialpadRequest?
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass

    var body: some ToolbarContent {
        ToolbarItem(placement: .topBarLeading) {
            Button("devices.title", systemImage: "chevron.backward", action: close)
                .accessibilityIdentifier("backToDevices")
        }
        ToolbarItem(placement: .principal) {
            Menu {
                ForEach(state.session.modems) { modem in
                    Button(modem.selectionLabel) {
                        selectModem(modem.id)
                    }
                }
            } label: {
                HStack(spacing: 4) {
                    Text(state.modem?.displayName ?? detailText("devices.title")).font(.headline).lineLimit(1).truncationMode(.tail)
                        .accessibilityIdentifier("detailModemTitle")
                    Image(systemName: "chevron.down").font(.caption)
                }.frame(width: horizontalSizeClass == .regular ? 320 : 200, height: 44).clipped()
            }
            .disabled(state.busy || settings.busy || switching)
            .accessibilityLabel(Text("detail.switchModem"))
            .accessibilityValue(state.modem?.displayName ?? "")
        }
        if tab == .overview {
            ToolbarItemGroup(placement: .topBarTrailing) {
                NavigationLink {
                    ModemSettingsView(state: settings)
                        .navigationTitle(settings.modem?.displayName ?? detailText("common.settings"))
                        .navigationBarTitleDisplayMode(.inline)
                } label: {
                    Label("common.settings", systemImage: "gearshape").labelStyle(.iconOnly)
                }
                .accessibilityIdentifier("modemSettings")
                if state.esim || state.modem?.simKind == "physical" {
                    NavigationLink { ModemInfoView(state: state) } label: {
                        Label("common.details", systemImage: "info.circle").labelStyle(.iconOnly)
                    }
                    .accessibilityIdentifier("modemInfo")
                }
            }
        }
        if tab == .messages {
            ToolbarItem(placement: .topBarTrailing) {
                Button("messages.new", systemImage: "square.and.pencil") { composingMessage = true }
                    .disabled(messages.modem?.sim.identifier.isEmpty != false)
                    .accessibilityIdentifier("new-message")
            }
        }
        if tab == .calls {
            ToolbarItemGroup(placement: .topBarTrailing) {
                Button("calls.recordings", systemImage: "waveform") { recordingsPresented = true }
                Button("calls.keypad", systemImage: "circle.grid.3x3.fill") {
                    dialpad = CallDialpadRequest()
                }
                    .disabled(callHistory.line == nil).accessibilityIdentifier("calls-keypad")
            }
        }
    }
}
