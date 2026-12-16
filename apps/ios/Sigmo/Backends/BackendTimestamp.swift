import Foundation

@propertyWrapper
struct BackendTimestamp: Decodable, Hashable, Sendable {
    let wrappedValue: String
    let projectedValue: Date?

    init(from decoder: Decoder) throws {
        wrappedValue = try decoder.singleValueContainer().decode(String.self)
        projectedValue = Self.parse(wrappedValue)
    }

    static func parse(_ value: String) -> Date? {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = formatter.date(from: value) { return date }
        formatter.formatOptions = [.withInternetDateTime]
        return formatter.date(from: value)
    }
}
