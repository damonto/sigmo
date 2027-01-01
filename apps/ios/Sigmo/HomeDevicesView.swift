import SwiftUI

struct HomeDevice: Identifiable {
    let session: BackendSession
    let modem: Modem
    var id: BackendDestination { .modem(session.id, modem.id) }
}

extension BackendStore {
    func homeDevices(backendID: UUID?, search: String = "") -> [HomeDevice] {
        let terms = search.split(whereSeparator: \.isWhitespace).map(String.init)
        return onlineSessions.filter {
            backendID == nil || backendID == $0.id
        }.flatMap { session in
            session.modems.compactMap { modem -> HomeDevice? in
                if terms.isEmpty { return HomeDevice(session: session, modem: modem) }
                let fields = [modem.displayName, modem.carrier, modem.number,
                              PhoneNumberDisplay.format(modem.number),
                              modem.number.filter(\.isNumber), session.configuration.name, modemValue(modem.simKind.rawValue)]
                guard terms.allSatisfy({ term in fields.contains { $0.localizedStandardContains(term) } }) else { return nil }
                return HomeDevice(session: session, modem: modem)
            }
        }
    }
}

struct HomeDevicesView: View {
    @Environment(BackendStore.self) private var store
    @Environment(CallsState.self) private var calls
    @Environment(\.demoSession) private var demoSession
    @State private var demo: DemoPresentation?
    @State private var demoFailure: BackendFailure?
    @State private var refreshFailure: BackendFailure?
    @Binding var backendID: UUID?
    @Binding var search: String
    var add: () -> Void
    var open: (BackendDestination) -> Void

    var body: some View {
        Group {
            if store.settings.backends.isEmpty && store.configurationLoaded && store.failure == nil {
                emptyState
            } else {
                list
            }
        }
        .background(Color(uiColor: .systemBackground))
        .detailErrorAlert(store.failure)
        .fullScreenCover(item: demoBinding) { demo in
            DemoView(presentation: demo, liveCalls: calls)
        }
    }

    private var emptyState: some View {
        ScrollView {
            VStack(spacing: 32) {
                VStack(spacing: 16) {
                    Image(systemName: "server.rack")
                        .font(.largeTitle)
                        .imageScale(.large)
                        .foregroundStyle(.secondary)
                        .accessibilityHidden(true)
                    Text("home.welcome.title")
                        .font(.title.bold())
                        .accessibilityAddTraits(.isHeader)
                    Text("home.welcome.description")
                        .foregroundStyle(.secondary)
                }

                VStack(spacing: 16) {
                    Button(action: add) {
                        Label("backends.connect", systemImage: "server.rack")
                            .frame(maxWidth: .infinity)
                    }
                    .glassProminentButtonStyle()
                    .controlSize(.large)
                    .accessibilityIdentifier("connectSigmo")

                    if demoSession == nil {
                        Button {
                            do { demo = try DemoPresentation() }
                            catch { demoFailure = .wrapping(error) }
                        } label: {
                            Text("demo.try")
                                .font(.body.weight(.semibold))
                                .frame(maxWidth: .infinity, minHeight: 44)
                                .contentShape(Rectangle())
                        }
                        .buttonStyle(.borderless)
                        .tint(.accentColor)
                        .disabled(calls.hasCall)
                        .accessibilityHint(Text("demo.entryDescription"))
                        .accessibilityIdentifier("tryDemo")
                    }
                }
            }
            .multilineTextAlignment(.center)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: 480)
            .padding(24)
            .frame(maxWidth: .infinity)
        }
        .defaultScrollAnchor(.center, for: .alignment)
        .scrollBounceBehavior(.basedOnSize)
        .detailErrorAlert($demoFailure)
        .accessibilityIdentifier("homeWelcome")
    }

    private var demoBinding: Binding<DemoPresentation?> {
        Binding(get: { demo }, set: { next in
            let previous = demo
            demo = next
            if previous?.id != next?.id {
                Task { await previous?.close() }
            }
        })
    }

    private var list: some View {
        let sessions = store.orderedSessions(backendID: backendID)
        let devices = store.homeDevices(backendID: backendID, search: search)
        let groups = Dictionary(grouping: devices, by: { $0.session.id })

        return List {
            ForEach(sessions) { session in
                if let devices = groups[session.id] {
                    Section {
                        ForEach(devices) { device in
                            deviceCard(device)
                        }
                    } header: {
                        Text(session.configuration.name)
                            .font(.subheadline.weight(.semibold))
                            .foregroundStyle(.primary)
                            .textCase(nil)
                            .listRowInsets(EdgeInsets(top: 0, leading: 0, bottom: 4, trailing: 0))
                            .accessibilityIdentifier("backendHeading-\(session.id)")
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .listSectionSpacing(16)
        .scrollContentBackground(.hidden)
        .contentMargins(.top, 0, for: .scrollContent)
        .overlay {
            if !store.settings.backends.isEmpty, devices.isEmpty {
                if !search.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    ContentUnavailableView.search(text: search)
                        .accessibilityIdentifier("homeSearchEmpty")
                        .allowsHitTesting(false)
                } else if !sessions.isEmpty && sessions.allSatisfy({ !$0.isRefreshing }) {
                    ContentUnavailableView("devices.empty", systemImage: "simcard")
                        .accessibilityIdentifier("homeDevicesEmpty")
                        .allowsHitTesting(false)
                }
            }
        }
        .scrollDismissesKeyboard(.interactively)
        .searchable(text: $search, placement: .navigationBarDrawer(displayMode: .always), prompt: "home.search")
        .textInputAutocapitalization(.never)
        .autocorrectionDisabled()
        .refreshable {
            await store.refreshAll()
            guard !Task.isCancelled else { return }
            refreshFailure = store.orderedSessions(backendID: backendID).compactMap(\.failure).first
        }
        .detailErrorAlert($refreshFailure)
    }

    private func deviceCard(_ device: HomeDevice) -> some View {
        Button { open(device.id) } label: {
            ModemCard(modem: device.modem, capabilities: device.session.capabilities ?? [],
                      backendID: device.session.id,
                      unreadCount: device.session.unreadCounts[device.modem.id] ?? 0)
        }
        .buttonStyle(.plain)
        .listRowInsets(EdgeInsets(top: 6, leading: 0, bottom: 6, trailing: 0))
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
        .accessibilityIdentifier("modem-\(device.session.id)-\(device.modem.id)")
        .foregroundTask(id: device.modem.switching) {
            if device.modem.switching == true { await device.session.refreshWhileSwitching(device.modem.id) }
        }
    }
}
