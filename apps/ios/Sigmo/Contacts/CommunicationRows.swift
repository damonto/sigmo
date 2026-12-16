import SwiftUI

struct CommunicationContactRows: View {
    let state: CommunicationState
    private var session: BackendSession { state.session }
    let showsContactIndex: Bool
    @Binding var selectedContactID: String?

    var body: some View {
        ForEach(contactSections) { group in
            Section {
                ForEach(group.contacts) { contact in
                    Button { selectedContactID = contact.id } label: {
                        HStack(spacing: 12) {
                            ContactAvatarView(session: session, contact: contact, size: 36)
                            VStack(alignment: .leading, spacing: 3) {
                                Text(contact.displayName).font(.body.weight(.medium)).foregroundStyle(.primary)
                                Text(session.configuration.name).font(.caption).foregroundStyle(.secondary)
                            }
                            Spacer(minLength: 0)
                        }
                        .padding(.vertical, 4)
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                }
            } header: {
                if !group.contacts.isEmpty { Text(group.title).font(.footnote).textCase(nil) }
            }
            .contactIndexLabel(group.title)
        }
    }

    private var contactSections: [ContactIndexSection] {
        let sections = ContactIndexSection.sections(state.contacts)
        if showsContactIndex { return sections }
        return sections.filter { !$0.contacts.isEmpty }
    }
}

struct CommunicationMessageRows: View {
    let state: CommunicationState
    private var session: BackendSession { state.session }
    @Binding var deleting: String?

    var body: some View {
        let threads = state.filteredThreads
        ForEach(threads) { thread in
            NavigationLink {
                CommunicationThreadView(session: session, thread: thread, lines: state.lines)
            } label: {
                messageRow(thread)
            }
            .listRowSeparator(thread.id == threads.first?.id ? .hidden : .automatic, edges: .top)
            .accessibilityIdentifier("conversation-\(thread.id)")
            .swipeActions(allowsFullSwipe: false) {
                Button { deleting = thread.id } label: { Image(systemName: "trash") }
                    .tint(.red)
                    .accessibilityLabel(Text("communication.delete"))
            }
        }
    }

    private func messageRow(_ thread: CommunicationThread) -> some View {
        MessageConversationRow(session: session, participant: thread.participant,
                               preview: thread.latestMessage.text, timestamp: thread.latestMessage.$timestamp,
                               unread: thread.unreadCount > 0 || thread.markedUnread,
                               line: "\(session.configuration.name) · \(thread.latestMessage.lineTitle)", showsDisclosure: false)
    }
}

struct CommunicationCallRows: View {
    let state: CommunicationState
    private var session: BackendSession { state.session }
    @Binding var deleting: String?
    @Binding var selectedCall: CallRecord?
    @Binding var action: CommunicationAction?

    var body: some View {
        let calls = state.filteredCalls
        ForEach(calls) { call in
            callRow(call)
                .listRowSeparator(call.id == calls.first?.id ? .hidden : .automatic, edges: .top)
                .swipeActions(allowsFullSwipe: false) {
                    if call.terminal {
                        Button { deleting = call.id } label: { Image(systemName: "trash") }
                            .tint(.red)
                            .accessibilityLabel(Text("communication.delete"))
                    }
                }
        }
    }

    private func callRow(_ call: CallRecord) -> some View {
        let line = state.lines.first { $0.id == call.profileId }
        return CallHistoryRow(record: call, session: session,
                              region: line?.region,
                              source: "\(session.configuration.name) · \(call.lineLabel ?? line?.displayLabel ?? session.modems.first { $0.id == call.modemId }?.communicationLabel ?? detailText("common.unknown"))",
                              select: { selectedCall = call },
                              callback: { action = CommunicationAction(number: call.number, calling: true, preferredModemID: call.modemId) })
    }
}

private extension Section where Parent: View, Content: View, Footer: View {
    @ViewBuilder
    func contactIndexLabel(_ title: String) -> some View {
        if #available(iOS 26.0, *) {
            sectionIndexLabel(title)
        } else {
            self
        }
    }
}
