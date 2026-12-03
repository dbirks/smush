import Foundation

enum TestResources {
    private final class BundleToken {}

    static var bundle: Bundle {
        #if SWIFT_PACKAGE
        return Bundle.module
        #else
        return Bundle(for: BundleToken.self)
        #endif
    }

    static func loadResource(name: String, ext: String, subdirectory: String? = nil) throws -> Data {
        let candidates: [URL?] = [
            subdirectory.flatMap { bundle.url(forResource: name, withExtension: ext, subdirectory: "Resources/\($0)") },
            bundle.url(forResource: name, withExtension: ext, subdirectory: "Resources"),
            subdirectory.flatMap { bundle.url(forResource: name, withExtension: ext, subdirectory: $0) },
            bundle.url(forResource: name, withExtension: ext)
        ]
        for case let url? in candidates {
            return try Data(contentsOf: url)
        }
        throw NSError(
            domain: "TestResources",
            code: 1,
            userInfo: [NSLocalizedDescriptionKey: "Missing resource \(name).\(ext) in \(subdirectory ?? "<root>")"]
        )
    }

    static func loadString(name: String, ext: String, subdirectory: String? = nil) throws -> String {
        let data = try loadResource(name: name, ext: ext, subdirectory: subdirectory)
        return String(decoding: data, as: UTF8.self)
    }

    static func fixtureURLs(in subdirectory: String, prefix: String = "") -> [URL] {
        let dirCandidates: [URL?] = [
            bundle.resourceURL?.appendingPathComponent("Resources/\(subdirectory)", isDirectory: true),
            bundle.resourceURL?.appendingPathComponent(subdirectory, isDirectory: true)
        ]
        for case let dir? in dirCandidates {
            if let urls = try? FileManager.default.contentsOfDirectory(
                at: dir,
                includingPropertiesForKeys: nil,
                options: [.skipsHiddenFiles]
            ) {
                return urls
                    .filter { $0.pathExtension == "json" && (prefix.isEmpty || $0.lastPathComponent.hasPrefix(prefix)) }
                    .sorted { $0.lastPathComponent < $1.lastPathComponent }
            }
        }
        return []
    }
}
