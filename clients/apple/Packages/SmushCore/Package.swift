// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "SmushCore",
    platforms: [
        .watchOS(.v10),
        .iOS(.v17),
        .macOS(.v14)
    ],
    products: [
        .library(
            name: "SmushCore",
            targets: ["SmushCore"]
        )
    ],
    targets: [
        .target(
            name: "CQuickJS",
            path: "Sources/CQuickJS",
            publicHeadersPath: "include"
        ),
        .target(
            name: "SmushCore",
            dependencies: ["CQuickJS"],
            path: "Sources/SmushCore",
            linkerSettings: [
                .linkedLibrary("sqlite3")
            ]
        ),
        .testTarget(
            name: "SmushCoreTests",
            dependencies: ["SmushCore"],
            path: "Tests/SmushCoreTests",
            resources: [
                .copy("Resources")
            ]
        )
    ]
)
