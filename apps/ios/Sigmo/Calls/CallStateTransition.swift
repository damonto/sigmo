import Foundation

@MainActor enum CallStateTransition {
    enum Decision { case reject, duplicate, apply }

    static func decide(_ record: CallRecord, replacing old: CallRecord?, line: CallLine) -> Decision {
        guard let old else { return .apply }
        guard CallIdentity(old, line: line) == CallIdentity(record, line: line),
              old.uuid == record.uuid, record.supersedes(old),
              !(old.connected && record.incoming) else { return .reject }
        return old == record ? .duplicate : .apply
    }

    static func timedOut(_ call: ActiveCall, now: Date) -> Bool {
        guard !call.answering, !call.endRequested, let record = call.record, record.incoming else { return false }
        return now.timeIntervalSince(record.date) > 60
    }
}
