import SwiftUI

// Each backend owns its subscription; this presenter serializes approval sheets
// across backends and advances only after SwiftUI finishes dismissing a sheet.
struct PeerTransferPresentation: ViewModifier {
    private struct Presentation: Identifiable {
        let session: BackendSession
        let request: PeerTransferRequest
        var id: String { "\(session.incarnationID)-\(request.id)-\(request.revision)-\(request.phase)" }
    }
    @Environment(BackendStore.self) private var store
    @State private var presented: Presentation?
    @State private var sheetOpen = false
    @State private var dismissing = false

    private var next: Presentation? {
        let sessions = store.orderedSessions()
        if let presented, sessions.contains(where: { $0 === presented.session }),
           presented.session.transferRequests.requests.contains(where: {
               $0.id == presented.request.id && $0.revision == presented.request.revision && $0.needsDecision
           }) { return presented }
        for session in sessions {
            if let request = session.transferRequests.current, request.needsDecision {
                return Presentation(session: session, request: request)
            }
        }
        for session in sessions {
            if let request = session.transferRequests.current {
                return Presentation(session: session, request: request)
            }
        }
        return nil
    }

    func body(content: Content) -> some View {
        content.background {
            ForEach(store.orderedSessions(), id: \.incarnationID) { session in
                PeerTransferRequestObserver(session: session)
            }
        }
        .onChange(of: next?.id, initial: true) { _, _ in reconcile() }
        .onChange(of: presented?.session.transferRequests.sending) { _, _ in reconcile() }
        .onChange(of: presented?.session.canAccessDevices) { _, _ in reconcile() }
        .sheet(isPresented: $sheetOpen, onDismiss: didDismiss) {
            if let presented {
                PeerTransferRequestSheet(session: presented.session, request: presented.request)
                    .interactiveDismissDisabled()
            }
        }
    }

    private func reconcile() {
        guard !dismissing else { return }
        if presented?.session.transferRequests.sending == true,
           presented?.session.canAccessDevices == true { return }
        if presented?.id == next?.id { return }
        if presented != nil {
            dismissing = true
            sheetOpen = false
            return
        }
        presented = next
        sheetOpen = next != nil
    }

    private func didDismiss() {
        presented = nil
        dismissing = false
        reconcile()
    }
}

private struct PeerTransferRequestObserver: View {
    let session: BackendSession
    private var identity: String {
        "\(session.accessRevision)-\(session.foreground)-\(session.canAccessDevices)-\(session.capabilities?.contains("esimTransfer") == true)"
    }
    var body: some View {
        Color.clear.frame(width: 0, height: 0)
            .task(id: identity) {
                guard session.foreground, session.canAccessDevices, session.capabilities?.contains("esimTransfer") == true, !session.isDemo else { return }
                await session.transferRequests.run(session: session)
            }
    }
}
