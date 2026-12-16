import SwiftUI

struct CommunicationThreadView: View {
    @Environment(CallsState.self) private var calls
    let session: BackendSession
    let thread: CommunicationThread
    var lines: [CommunicationLine] = []
    @State private var state: CommunicationThreadState
    @State private var action: CommunicationAction?
    @State private var composer: CommunicationComposerState
    @State private var pendingSend: UUID?
    @State private var visibleIDs: Set<Int64> = []
    @Environment(\.nativePush) private var push
    @Environment(\.scenePhase) private var scenePhase
    init(session: BackendSession, thread: CommunicationThread, lines: [CommunicationLine] = []) {
        self.session = session; self.thread = thread; self.lines = lines
        _state = State(initialValue: CommunicationThreadState(session: session, threadID: thread.id))
        _composer = State(initialValue: CommunicationComposerState(session: session, action: CommunicationAction(number: thread.participant, preferredModemID: thread.latestMessage.modemId)))
    }

    var body: some View {
        MessageTimeline(messages: timeline, loading: state.loading,
                        older: state.cursor.isEmpty ? nil : { Task { await state.load(more: true) } },
                        visible: { id, visible in
                            if visible { visibleIDs.insert(id) } else { visibleIDs.remove(id) }
                        }, refresh: { await state.load() })
        .navigationTitle(calls.name(number: thread.participant, session: session))
        .navigationBarTitleDisplayMode(.inline)
        .toolbar(.hidden, for: .tabBar)
        .insetBar(edge: .bottom) {
            MessageComposer(text: $composer.text, sending: composer.busy, enabled: composer.selected != nil) {
                pendingSend = UUID()
            }
        }
        .toolbar {
            ToolbarItem(placement: .principal) {
                VStack(spacing: 2) {
                    Text(calls.name(number: thread.participant, session: session)).font(.headline).lineLimit(1)
                    CommunicationModemPicker(state: composer, compact: true)
                }
            }
            ToolbarItem(placement: .topBarTrailing) {
              Menu {
                Button("communication.dial", systemImage: "phone") { action = CommunicationAction(number: thread.participant, calling: true, preferredModemID: thread.latestMessage.modemId) }
                NavigationLink("communication.addContact") { SaveContactNumberView(session: session, number: thread.participant) }
              } label: { Image(systemName: "ellipsis.circle") }
            }
        }
        .communicationActions($action, session: session, sent: { Task { await state.load(preserve: true, force: true) } })
        .detailErrorAlert($state.failure)
        .foregroundTask(id: push?.eventRevision) {
            await state.load(preserve: state.loaded, force: true)
        }
        .task {
            while !Task.isCancelled {
                do { try await Task.sleep(for: .seconds(10)) } catch { return }
                await state.poll()
            }
        }
        .task { await composer.load(); if !Task.isCancelled { state.failure = composer.failure } }
        .foregroundTask(id: visibleIDs) {
            do { try await Task.sleep(for: .milliseconds(150)) } catch { return }
            await acknowledgeVisibleMessages()
        }
        .task(id: pendingSend) {
            guard let pendingSend, !Task.isCancelled else { return }
            if await composer.send() { await state.load(preserve: true, force: true) }
            else if !Task.isCancelled { state.failure = composer.failure }
            if self.pendingSend == pendingSend { self.pendingSend = nil }
        }
        .onAppear { updateVisibility() }
        .onChange(of: visibility) { _, _ in updateVisibility() }
        .onDisappear {
            pendingSend = nil
            if push?.visibleThread == visibility { push?.visibleThread = nil }
        }
        .onChange(of: scenePhase) { _, phase in
            updateVisibility()
        }
    }
    private var timeline: [MessageTimelineItem] {
        state.messages.map { message in
            MessageTimelineItem(message, source: "\(session.configuration.name) · \(message.lineTitle)")
        }
    }

    private var visibility: PushThread {
        PushThread(backendID: push?.backendID(sessionID: session.id) ?? "", participant: thread.participant,
                   conversationIDs: Set(state.messages.map(\.conversationId)).union([thread.latestMessage.conversationId]))
    }

    private func updateVisibility() {
        if scenePhase == .active { push?.visibleThread = visibility }
        else if push?.visibleThread == visibility { push?.visibleThread = nil }
    }

    private func acknowledgeVisibleMessages() async {
        let conversations = Set(state.messages.filter { visibleIDs.contains($0.id) && $0.incoming && !$0.read }.map(\.conversationId))
        guard let badge = await state.acknowledge(visibleIDs) else { return }
        push?.record(badge, sessionID: session.id)
        for id in conversations { await push?.removeNotifications(backendID: badge.backendId, conversationID: id) }
    }
}
