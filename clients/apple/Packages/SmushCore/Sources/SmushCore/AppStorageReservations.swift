import Foundation

// Serializes quota checks and writes across brokers in this process.
final class AppStorageReservations: @unchecked Sendable {
    static let shared = AppStorageReservations()
    private let lock = NSRecursiveLock()
    private var reservations: [String: Int] = [:]

    func withLock<T>(_ body: () throws -> T) rethrows -> T {
        lock.lock()
        defer { lock.unlock() }
        return try body()
    }

    func reserved(_ key: String) -> Int { reservations[key, default: 0] }
    func add(_ bytes: Int, for key: String) { reservations[key, default: 0] += bytes }
    func remove(_ bytes: Int, for key: String) {
        let remaining = reservations[key, default: 0] - bytes
        if remaining == 0 { reservations.removeValue(forKey: key) }
        else { reservations[key] = remaining }
    }
}
