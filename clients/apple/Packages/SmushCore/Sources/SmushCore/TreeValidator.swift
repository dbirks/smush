import Foundation

public enum TreeProfile: String, Sendable, Equatable {
    case watch
    case phone

    public var maxNodes: Int {
        switch self {
        case .watch: return 500
        case .phone: return 2000
        }
    }

    public var maxBytes: Int {
        switch self {
        case .watch: return 256 * 1024
        case .phone: return 1024 * 1024
        }
    }

    public var maxDepth: Int { 32 }
    public var maxChildrenPerNode: Int { 500 }

    /// Per-app local SQLite storage quota (K-03): 20 MiB on watch, 100 MiB on phone.
    public var maxAppStorageBytes: Int {
        switch self {
        case .watch: return 20 * 1024 * 1024
        case .phone: return 100 * 1024 * 1024
        }
    }
}

public enum TreeValidationError: Error, LocalizedError, Sendable, Equatable {
    case unsupportedProtocol(Int)
    case invalidInstanceId(String)
    case negativeRevision(Int)
    case payloadTooLarge(actual: Int, limit: Int)
    case maxDepthExceeded(actual: Int, limit: Int)
    case maxNodesExceeded(actual: Int, limit: Int)
    case invalidNodeId(String)
    case duplicateNodeId(String)
    case unknownNodeType(String)
    case tooManyChildren(nodeId: String, count: Int)
    case leafNodeHasChildren(nodeId: String, type: String)
    case invalidProp(nodeId: String, key: String, reason: String)
    case unknownProp(nodeId: String, key: String)
    case missingRequiredProp(nodeId: String, key: String)
    case invalidHandlerToken(nodeId: String, key: String, value: String)

    public var errorDescription: String? {
        switch self {
        case .unsupportedProtocol(let v):
            return "Unsupported UI protocol version: \(v)"
        case .invalidInstanceId(let id):
            return "Invalid instanceId: '\(id)'"
        case .negativeRevision(let rev):
            return "Revision must be non-negative, got \(rev)"
        case .payloadTooLarge(let actual, let limit):
            return "UI tree serialized size \(actual) exceeds limit \(limit)"
        case .maxDepthExceeded(let actual, let limit):
            return "UI tree depth \(actual) exceeds limit \(limit)"
        case .maxNodesExceeded(let actual, let limit):
            return "UI tree node count \(actual) exceeds limit \(limit)"
        case .invalidNodeId(let id):
            return "Invalid node id: '\(id)'"
        case .duplicateNodeId(let id):
            return "Duplicate node id: '\(id)'"
        case .unknownNodeType(let type):
            return "Unknown UI node type: '\(type)'"
        case .tooManyChildren(let nodeId, let count):
            return "Node '\(nodeId)' has \(count) children (limit 500)"
        case .leafNodeHasChildren(let nodeId, let type):
            return "Leaf node '\(nodeId)' of type '\(type)' cannot have children"
        case .invalidProp(let nodeId, let key, let reason):
            return "Invalid prop '\(key)' on node '\(nodeId)': \(reason)"
        case .unknownProp(let nodeId, let key):
            return "Unknown prop '\(key)' on node '\(nodeId)'"
        case .missingRequiredProp(let nodeId, let key):
            return "Missing required prop '\(key)' on node '\(nodeId)'"
        case .invalidHandlerToken(let nodeId, let key, let value):
            return "Invalid handler token '\(value)' for '\(key)' on node '\(nodeId)'"
        }
    }
}

public enum TreeValidator {
    private static let commonProps: Set<String> = [
        "key", "accessibilityLabel", "accessibilityHint", "testId", "hidden", "style"
    ]

    private static let styleProps: Set<String> = [
        "color", "background", "padding", "paddingH", "paddingV", "cornerRadius",
        "fontSize", "fontWeight", "textAlign", "flex", "align", "opacity"
    ]

    private static let colorTokens: Set<String> = [
        "primary", "secondary", "accent", "danger", "success", "warning",
        "muted", "background", "surface", "text", "textSecondary"
    ]

    private static let iconNames: Set<String> = [
        "mic", "check", "close", "plus", "minus", "trash", "gear", "back", "forward",
        "home", "list", "star", "heart", "info", "warning", "error", "refresh", "send",
        "search", "play", "pause", "stop", "cloud", "cloud-off", "lock", "unlock",
        "user", "bolt", "clock"
    ]

    private static let fontSizes: Set<String> = [
        "caption", "footnote", "body", "headline", "title", "largeTitle"
    ]

    private static let fontWeights: Set<String> = [
        "regular", "medium", "semibold", "bold"
    ]

    private static let textAligns: Set<String> = [
        "leading", "center", "trailing"
    ]

    private static let styleAligns: Set<String> = [
        "leading", "center", "trailing", "stretch"
    ]

    private static let stackAlignments: Set<String> = [
        "leading", "center", "trailing", "top", "bottom", "stretch"
    ]

    private static let buttonRoles: Set<String> = [
        "default", "primary", "destructive", "cancel"
    ]

    public static func validate(
        _ tree: UiTree,
        profile: TreeProfile,
        rawByteCount: Int? = nil
    ) throws {
        guard tree.protocolVersion == 1 else {
            throw TreeValidationError.unsupportedProtocol(tree.protocolVersion)
        }
        guard !tree.instanceId.isEmpty, tree.instanceId.count <= 64 else {
            throw TreeValidationError.invalidInstanceId(tree.instanceId)
        }
        guard tree.revision >= 0 else {
            throw TreeValidationError.negativeRevision(tree.revision)
        }

        let byteCount: Int
        if let rawByteCount {
            byteCount = rawByteCount
        } else {
            byteCount = try JSONEncoder().encode(tree).count
        }
        guard byteCount <= profile.maxBytes else {
            throw TreeValidationError.payloadTooLarge(actual: byteCount, limit: profile.maxBytes)
        }

        var seenIds = Set<String>()
        var totalNodes = 0
        try validateNode(
            tree.root,
            depth: 1,
            profile: profile,
            seenIds: &seenIds,
            totalNodes: &totalNodes
        )
    }

    private static func validateNode(
        _ node: UiNode,
        depth: Int,
        profile: TreeProfile,
        seenIds: inout Set<String>,
        totalNodes: inout Int
    ) throws {
        if depth > profile.maxDepth {
            throw TreeValidationError.maxDepthExceeded(actual: depth, limit: profile.maxDepth)
        }

        totalNodes += 1
        if totalNodes > profile.maxNodes {
            throw TreeValidationError.maxNodesExceeded(actual: totalNodes, limit: profile.maxNodes)
        }

        guard matches(node.id, pattern: "^[A-Za-z0-9_.:-]{1,64}$") else {
            throw TreeValidationError.invalidNodeId(node.id)
        }
        guard seenIds.insert(node.id).inserted else {
            throw TreeValidationError.duplicateNodeId(node.id)
        }

        guard let knownType = KnownUiNodeType(rawValue: node.type) else {
            throw TreeValidationError.unknownNodeType(node.type)
        }

        if node.children.count > profile.maxChildrenPerNode {
            throw TreeValidationError.tooManyChildren(nodeId: node.id, count: node.children.count)
        }
        if knownType.isLeaf && !node.children.isEmpty {
            throw TreeValidationError.leafNodeHasChildren(nodeId: node.id, type: node.type)
        }

        try validateProps(node.props, nodeId: node.id, type: knownType)

        for child in node.children {
            try validateNode(
                child,
                depth: depth + 1,
                profile: profile,
                seenIds: &seenIds,
                totalNodes: &totalNodes
            )
        }
    }

    private static func validateProps(
        _ props: [String: JSONValue],
        nodeId: String,
        type: KnownUiNodeType
    ) throws {
        let allowed = allowedProps(for: type)
        for key in props.keys where !allowed.contains(key) {
            throw TreeValidationError.unknownProp(nodeId: nodeId, key: key)
        }

        try validateCommonProps(props, nodeId: nodeId)

        switch type {
        case .Screen:
            try checkOptionalText(props["title"], nodeId: nodeId, key: "title")

        case .VStack, .HStack, .ZStack:
            try checkOptionalSpace(props["spacing"], nodeId: nodeId, key: "spacing")
            try checkOptionalEnum(props["alignment"], in: stackAlignments, nodeId: nodeId, key: "alignment")

        case .ScrollView:
            try checkOptionalEnum(props["axis"], in: ["vertical", "horizontal"], nodeId: nodeId, key: "axis")

        case .Text:
            guard let textVal = props["text"] else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "text")
            }
            try checkText(textVal, nodeId: nodeId, key: "text")
            if let limitVal = props["lineLimit"] {
                guard let intVal = limitVal.intValue, (1...100).contains(intVal) else {
                    throw TreeValidationError.invalidProp(nodeId: nodeId, key: "lineLimit", reason: "must be integer 1..100")
                }
            }

        case .Button:
            try checkOptionalText(props["label"], nodeId: nodeId, key: "label")
            try checkOptionalString(props["icon"], maxLen: 64, nodeId: nodeId, key: "icon")
            try checkOptionalEnum(props["role"], in: buttonRoles, nodeId: nodeId, key: "role")
            try checkOptionalBool(props["disabled"], nodeId: nodeId, key: "disabled")
            try checkOptionalHandler(props["onPress"], nodeId: nodeId, key: "onPress")

        case .Icon:
            guard let nameVal = props["name"] else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "name")
            }
            try checkEnum(nameVal, in: iconNames, nodeId: nodeId, key: "name")
            try checkOptionalNumberRange(props["size"], min: 8, max: 96, nodeId: nodeId, key: "size")

        case .Image:
            guard let assetVal = props["asset"] else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "asset")
            }
            guard let s = assetVal.stringValue, matches(s, pattern: "^[A-Za-z0-9_./-]{1,128}$"), !s.contains("..") else {
                throw TreeValidationError.invalidProp(nodeId: nodeId, key: "asset", reason: "invalid asset path")
            }
            try checkOptionalNumberRange(props["width"], min: 1, max: 2048, nodeId: nodeId, key: "width")
            try checkOptionalNumberRange(props["height"], min: 1, max: 2048, nodeId: nodeId, key: "height")
            try checkOptionalEnum(props["fit"], in: ["contain", "cover"], nodeId: nodeId, key: "fit")

        case .List:
            try checkOptionalHandler(props["onEndReached"], nodeId: nodeId, key: "onEndReached")

        case .Divider, .Spacer:
            break

        case .TextInput:
            try checkOptionalText(props["value"], nodeId: nodeId, key: "value")
            try checkOptionalText(props["placeholder"], nodeId: nodeId, key: "placeholder")
            try checkOptionalBool(props["multiline"], nodeId: nodeId, key: "multiline")
            try checkOptionalBool(props["dictation"], nodeId: nodeId, key: "dictation")
            if let maxLenVal = props["maxLength"] {
                guard let intVal = maxLenVal.intValue, (1...4096).contains(intVal) else {
                    throw TreeValidationError.invalidProp(nodeId: nodeId, key: "maxLength", reason: "must be integer 1..4096")
                }
            }
            try checkOptionalHandler(props["onChange"], nodeId: nodeId, key: "onChange")
            try checkOptionalHandler(props["onSubmit"], nodeId: nodeId, key: "onSubmit")

        case .Toggle:
            try checkOptionalText(props["label"], nodeId: nodeId, key: "label")
            guard let valueVal = props["value"] else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "value")
            }
            guard valueVal.boolValue != nil else {
                throw TreeValidationError.invalidProp(nodeId: nodeId, key: "value", reason: "must be boolean")
            }
            try checkOptionalBool(props["disabled"], nodeId: nodeId, key: "disabled")
            try checkOptionalHandler(props["onToggle"], nodeId: nodeId, key: "onToggle")

        case .Picker:
            try checkOptionalText(props["label"], nodeId: nodeId, key: "label")
            try checkOptionalString(props["value"], maxLen: 256, nodeId: nodeId, key: "value")
            guard let optsVal = props["options"], let opts = optsVal.arrayValue else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "options")
            }
            guard opts.count <= 100 else {
                throw TreeValidationError.invalidProp(nodeId: nodeId, key: "options", reason: "max 100 options")
            }
            for item in opts {
                guard let obj = item.objectValue,
                      Set(obj.keys).isSubset(of: ["value", "label"]),
                      let val = obj["value"]?.stringValue, val.count <= 256,
                      let lbl = obj["label"]?.stringValue, lbl.count <= 4096 else {
                    throw TreeValidationError.invalidProp(nodeId: nodeId, key: "options", reason: "invalid option object")
                }
            }
            try checkOptionalHandler(props["onChange"], nodeId: nodeId, key: "onChange")

        case .Slider:
            guard let valueVal = props["value"], valueVal.doubleValue != nil else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "value")
            }
            try checkOptionalNumber(props["min"], nodeId: nodeId, key: "min")
            try checkOptionalNumber(props["max"], nodeId: nodeId, key: "max")
            if let stepVal = props["step"] {
                guard let d = stepVal.doubleValue, d > 0 else {
                    throw TreeValidationError.invalidProp(nodeId: nodeId, key: "step", reason: "must be > 0")
                }
            }
            try checkOptionalText(props["label"], nodeId: nodeId, key: "label")
            try checkOptionalHandler(props["onChange"], nodeId: nodeId, key: "onChange")

        case .Progress:
            try checkOptionalNumberRange(props["value"], min: 0, max: 1, nodeId: nodeId, key: "value")
            try checkOptionalText(props["label"], nodeId: nodeId, key: "label")

        case .NavigationLink:
            guard let labelVal = props["label"] else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "label")
            }
            try checkText(labelVal, nodeId: nodeId, key: "label")
            try checkOptionalHandler(props["onPress"], nodeId: nodeId, key: "onPress")

        case .Modal:
            guard let openVal = props["open"] else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "open")
            }
            guard openVal.boolValue != nil else {
                throw TreeValidationError.invalidProp(nodeId: nodeId, key: "open", reason: "must be boolean")
            }
            try checkOptionalText(props["title"], nodeId: nodeId, key: "title")
            try checkOptionalHandler(props["onDismiss"], nodeId: nodeId, key: "onDismiss")

        case .EmptyState:
            guard let titleVal = props["title"] else {
                throw TreeValidationError.missingRequiredProp(nodeId: nodeId, key: "title")
            }
            try checkText(titleVal, nodeId: nodeId, key: "title")
            try checkOptionalText(props["message"], nodeId: nodeId, key: "message")
            try checkOptionalString(props["icon"], maxLen: 64, nodeId: nodeId, key: "icon")
        }
    }

    private static func allowedProps(for type: KnownUiNodeType) -> Set<String> {
        switch type {
        case .Screen: return commonProps.union(["title"])
        case .VStack, .HStack, .ZStack: return commonProps.union(["spacing", "alignment"])
        case .ScrollView: return commonProps.union(["axis"])
        case .Text: return commonProps.union(["text", "lineLimit"])
        case .Button: return commonProps.union(["label", "icon", "role", "disabled", "onPress"])
        case .Icon: return commonProps.union(["name", "size"])
        case .Image: return commonProps.union(["asset", "width", "height", "fit"])
        case .List: return commonProps.union(["onEndReached"])
        case .Divider, .Spacer: return commonProps
        case .TextInput: return commonProps.union(["value", "placeholder", "multiline", "maxLength", "dictation", "onChange", "onSubmit"])
        case .Toggle: return commonProps.union(["label", "value", "disabled", "onToggle"])
        case .Picker: return commonProps.union(["label", "value", "options", "onChange"])
        case .Slider: return commonProps.union(["value", "min", "max", "step", "label", "onChange"])
        case .Progress: return commonProps.union(["value", "label"])
        case .NavigationLink: return commonProps.union(["label", "onPress"])
        case .Modal: return commonProps.union(["open", "title", "onDismiss"])
        case .EmptyState: return commonProps.union(["title", "message", "icon"])
        }
    }

    private static func validateCommonProps(_ props: [String: JSONValue], nodeId: String) throws {
        try checkOptionalString(props["key"], maxLen: 128, nodeId: nodeId, key: "key")
        try checkOptionalText(props["accessibilityLabel"], nodeId: nodeId, key: "accessibilityLabel")
        try checkOptionalText(props["accessibilityHint"], nodeId: nodeId, key: "accessibilityHint")
        try checkOptionalString(props["testId"], maxLen: 64, nodeId: nodeId, key: "testId")
        try checkOptionalBool(props["hidden"], nodeId: nodeId, key: "hidden")

        if let styleVal = props["style"] {
            guard let style = styleVal.objectValue else {
                throw TreeValidationError.invalidProp(nodeId: nodeId, key: "style", reason: "must be object")
            }
            for k in style.keys where !styleProps.contains(k) {
                throw TreeValidationError.invalidProp(nodeId: nodeId, key: "style.\(k)", reason: "unknown style property")
            }
            try checkOptionalColor(style["color"], nodeId: nodeId, key: "style.color")
            try checkOptionalColor(style["background"], nodeId: nodeId, key: "style.background")
            try checkOptionalSpace(style["padding"], nodeId: nodeId, key: "style.padding")
            try checkOptionalSpace(style["paddingH"], nodeId: nodeId, key: "style.paddingH")
            try checkOptionalSpace(style["paddingV"], nodeId: nodeId, key: "style.paddingV")
            try checkOptionalSpace(style["cornerRadius"], nodeId: nodeId, key: "style.cornerRadius")
            try checkOptionalEnum(style["fontSize"], in: fontSizes, nodeId: nodeId, key: "style.fontSize")
            try checkOptionalEnum(style["fontWeight"], in: fontWeights, nodeId: nodeId, key: "style.fontWeight")
            try checkOptionalEnum(style["textAlign"], in: textAligns, nodeId: nodeId, key: "style.textAlign")
            try checkOptionalNumberRange(style["flex"], min: 0, max: 12, nodeId: nodeId, key: "style.flex")
            try checkOptionalEnum(style["align"], in: styleAligns, nodeId: nodeId, key: "style.align")
            try checkOptionalNumberRange(style["opacity"], min: 0, max: 1, nodeId: nodeId, key: "style.opacity")
        }
    }

    private static func checkOptionalColor(_ val: JSONValue?, nodeId: String, key: String) throws {
        guard let val else { return }
        guard let s = val.stringValue else {
            throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "must be string")
        }
        if colorTokens.contains(s) { return }
        if matches(s, pattern: "^#[0-9a-fA-F]{6}([0-9a-fA-F]{2})?$") { return }
        throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "invalid color '\(s)'")
    }

    private static func checkText(_ val: JSONValue, nodeId: String, key: String) throws {
        guard let s = val.stringValue, s.count <= 4096 else {
            throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "must be string <= 4096 chars")
        }
    }

    private static func checkOptionalText(_ val: JSONValue?, nodeId: String, key: String) throws {
        guard let val else { return }
        try checkText(val, nodeId: nodeId, key: key)
    }

    private static func checkOptionalString(_ val: JSONValue?, maxLen: Int, nodeId: String, key: String) throws {
        guard let val else { return }
        guard let s = val.stringValue, s.count <= maxLen else {
            throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "must be string <= \(maxLen) chars")
        }
    }

    private static func checkOptionalBool(_ val: JSONValue?, nodeId: String, key: String) throws {
        guard let val else { return }
        guard val.boolValue != nil else {
            throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "must be boolean")
        }
    }

    private static func checkOptionalSpace(_ val: JSONValue?, nodeId: String, key: String) throws {
        try checkOptionalNumberRange(val, min: 0, max: 64, nodeId: nodeId, key: key)
    }

    private static func checkOptionalNumber(_ val: JSONValue?, nodeId: String, key: String) throws {
        guard let val else { return }
        guard val.doubleValue != nil else {
            throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "must be number")
        }
    }

    private static func checkOptionalNumberRange(
        _ val: JSONValue?,
        min: Double,
        max: Double,
        nodeId: String,
        key: String
    ) throws {
        guard let val else { return }
        guard let d = val.doubleValue, d >= min, d <= max else {
            throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "must be number in \(min)...\(max)")
        }
    }

    private static func checkEnum(_ val: JSONValue, in set: Set<String>, nodeId: String, key: String) throws {
        guard let s = val.stringValue, set.contains(s) else {
            throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "unsupported enum value")
        }
    }

    private static func checkOptionalEnum(_ val: JSONValue?, in set: Set<String>, nodeId: String, key: String) throws {
        guard let val else { return }
        try checkEnum(val, in: set, nodeId: nodeId, key: key)
    }

    private static func checkOptionalHandler(_ val: JSONValue?, nodeId: String, key: String) throws {
        guard let val else { return }
        guard let s = val.stringValue else {
            throw TreeValidationError.invalidProp(nodeId: nodeId, key: key, reason: "handler must be string token")
        }
        guard matches(s, pattern: "^h[0-9]{1,15}$") else {
            throw TreeValidationError.invalidHandlerToken(nodeId: nodeId, key: key, value: s)
        }
    }

    private static func matches(_ string: String, pattern: String) -> Bool {
        guard let range = string.range(of: pattern, options: .regularExpression) else {
            return false
        }
        return range == string.startIndex..<string.endIndex
    }
}
