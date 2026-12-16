import Foundation

protocol MessagePage: Sendable {
    associatedtype Message: Identifiable & Sendable where Message.ID == Int64
    var items: [Message] { get }
    var nextCursor: String { get }
}

extension ConversationMessagePage: MessagePage {}
extension CommunicationPage: MessagePage where Item == CommunicationMessage {}

struct MessagePagination<Page: MessagePage>: Sendable {
    let lastPage: Page
    let messages: [Page.Message]
    let cursor: String
    let head: String?

    @MainActor
    static func load(existing: [Page.Message], cursor: String, head: String?, more: Bool, preserve: Bool,
                     fetch: (String) async throws -> Page) async throws -> Self {
        let start = more ? cursor : ""
        var visited: Set<String> = [start]
        let known = Set(existing.map(\.id))
        var received: [Int64: Page.Message] = [:]
        var page = try await fetch(start)
        let refreshedHead = page.nextCursor
        var overlapping = false
        while true {
            try Task.checkCancellation()
            let ids = Set(page.items.map(\.id))
            if ids.isEmpty {
                guard page.nextCursor.isEmpty else { throw BackendFailure.local("api.invalidResponse") }
                break
            }
            let previousCount = received.count
            for message in page.items { received[message.id] = message }
            // A different cursor alone does not guarantee forward progress.
            guard received.count > previousCount else { throw BackendFailure.local("api.invalidResponse") }
            overlapping = !known.isDisjoint(with: ids)
            // A changed snapshot can contain older imports behind already visible pages.
            let catchUp = !more && preserve && !known.isEmpty && !overlapping && received.count < 1000
            let skipKnown = more && ids.isSubset(of: known)
            guard !page.nextCursor.isEmpty else { break }
            guard visited.insert(page.nextCursor).inserted else { throw BackendFailure.local("api.invalidResponse") }
            guard catchUp || skipKnown else { break }
            page = try await fetch(page.nextCursor)
        }
        let retain = preserve && overlapping
        if more || retain {
            for message in existing where received[message.id] == nil { received[message.id] = message }
        }
        let next = !more && retain && refreshedHead == head ? cursor : page.nextCursor
        return Self(lastPage: page, messages: Array(received.values), cursor: next, head: more ? head : refreshedHead)
    }
}
