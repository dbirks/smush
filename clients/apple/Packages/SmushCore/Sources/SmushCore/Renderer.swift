import SwiftUI

public struct UiTreeView: View {
    public let tree: UiTree
    public let onEvent: @Sendable (UiEvent) -> Void

    public init(tree: UiTree, onEvent: @escaping @Sendable (UiEvent) -> Void) {
        self.tree = tree
        self.onEvent = onEvent
    }

    public var body: some View {
        UiNodeView(
            node: tree.root,
            instanceId: tree.instanceId,
            revision: tree.revision,
            onEvent: onEvent
        )
    }
}

public struct UiNodeView: View {
    public let node: UiNode
    public let instanceId: String
    public let revision: Int
    public let onEvent: @Sendable (UiEvent) -> Void

    public init(
        node: UiNode,
        instanceId: String,
        revision: Int,
        onEvent: @escaping @Sendable (UiEvent) -> Void
    ) {
        self.node = node
        self.instanceId = instanceId
        self.revision = revision
        self.onEvent = onEvent
    }

    public var body: some View {
        if node.props["hidden"]?.boolValue == true {
            EmptyView()
        } else {
            coreView
                .modifier(CommonNodeModifier(props: node.props))
        }
    }

    @ViewBuilder
    private var coreView: some View {
        switch node.type {
        case KnownUiNodeType.Screen.rawValue:
            screenView

        case KnownUiNodeType.VStack.rawValue:
            VStack(
                alignment: horizontalAlignment(node.props["alignment"]?.stringValue),
                spacing: cgFloat(node.props["spacing"]) ?? 8
            ) {
                childViews
            }

        case KnownUiNodeType.HStack.rawValue:
            HStack(
                alignment: verticalAlignment(node.props["alignment"]?.stringValue),
                spacing: cgFloat(node.props["spacing"]) ?? 8
            ) {
                childViews
            }

        case KnownUiNodeType.ZStack.rawValue:
            ZStack(alignment: zAlignment(node.props["alignment"]?.stringValue)) {
                childViews
            }

        case KnownUiNodeType.ScrollView.rawValue:
            let axis: Axis.Set = node.props["axis"]?.stringValue == "horizontal" ? .horizontal : .vertical
            ScrollView(axis) {
                childViews
            }

        case KnownUiNodeType.Text.rawValue:
            let text = node.props["text"]?.stringValue ?? ""
            let lineLimit = node.props["lineLimit"]?.intValue
            Text(text)
                .lineLimit(lineLimit)

        case KnownUiNodeType.Button.rawValue:
            buttonView

        case KnownUiNodeType.Toggle.rawValue:
            toggleView

        case KnownUiNodeType.TextInput.rawValue:
            SmushTextInputView(
                node: node,
                instanceId: instanceId,
                revision: revision,
                onEvent: onEvent
            )

        case KnownUiNodeType.Progress.rawValue:
            progressView

        case KnownUiNodeType.Divider.rawValue:
            Divider()

        case KnownUiNodeType.Spacer.rawValue:
            Spacer()

        case KnownUiNodeType.List.rawValue:
            listView

        case KnownUiNodeType.EmptyState.rawValue:
            emptyStateView

        case KnownUiNodeType.Icon.rawValue:
            iconView

        default:
            unsupportedView(type: node.type)
        }
    }

    @ViewBuilder
    private var childViews: some View {
        ForEach(node.children) { child in
            UiNodeView(
                node: child,
                instanceId: instanceId,
                revision: revision,
                onEvent: onEvent
            )
        }
    }

    @ViewBuilder
    private var screenView: some View {
        let content = VStack(alignment: .leading, spacing: 8) {
            childViews
        }
        .frame(maxWidth: .infinity, alignment: .leading)

        if let title = node.props["title"]?.stringValue, !title.isEmpty {
            content.navigationTitle(title)
        } else {
            content
        }
    }

    @ViewBuilder
    private var buttonView: some View {
        let labelText = node.props["label"]?.stringValue ?? ""
        let iconName = node.props["icon"]?.stringValue
        let roleName = node.props["role"]?.stringValue
        let disabled = node.props["disabled"]?.boolValue ?? false
        let handlerId = node.props["onPress"]?.stringValue

        let buttonRole: ButtonRole? = {
            switch roleName {
            case "destructive": return .destructive
            case "cancel": return .cancel
            default: return nil
            }
        }()

        let btn = Button(role: buttonRole) {
            guard let handlerId else { return }
            onEvent(
                UiEvent(
                    instanceId: instanceId,
                    revision: revision,
                    nodeId: node.id,
                    eventType: .press,
                    handlerId: handlerId
                )
            )
        } label: {
            if !node.children.isEmpty {
                childViews
            } else {
                HStack(spacing: 6) {
                    if let iconName {
                        Image(systemName: SFSymbolMapper.symbol(for: iconName))
                    }
                    if !labelText.isEmpty {
                        Text(labelText)
                    }
                }
            }
        }
        .disabled(disabled || handlerId == nil)

        if roleName == "primary" {
            btn.buttonStyle(.borderedProminent)
        } else {
            btn
        }
    }

    @ViewBuilder
    private var toggleView: some View {
        let label = node.props["label"]?.stringValue ?? ""
        let value = node.props["value"]?.boolValue ?? false
        let disabled = node.props["disabled"]?.boolValue ?? false
        let handlerId = node.props["onToggle"]?.stringValue

        let binding = Binding<Bool>(
            get: { value },
            set: { newValue in
                guard let handlerId else { return }
                onEvent(
                    UiEvent(
                        instanceId: instanceId,
                        revision: revision,
                        nodeId: node.id,
                        eventType: .toggle,
                        handlerId: handlerId,
                        payload: UiEventPayload(value: .bool(newValue))
                    )
                )
            }
        )

        Toggle(label, isOn: binding)
            .disabled(disabled || handlerId == nil)
    }

    @ViewBuilder
    private var progressView: some View {
        let value = node.props["value"]?.doubleValue
        let label = node.props["label"]?.stringValue
        if let value {
            if let label, !label.isEmpty {
                ProgressView(label, value: min(max(value, 0), 1))
            } else {
                ProgressView(value: min(max(value, 0), 1))
            }
        } else {
            if let label, !label.isEmpty {
                ProgressView(label)
            } else {
                ProgressView()
            }
        }
    }

    @ViewBuilder
    private var listView: some View {
        let endHandler = node.props["onEndReached"]?.stringValue
        List {
            ForEach(node.children) { child in
                UiNodeView(
                    node: child,
                    instanceId: instanceId,
                    revision: revision,
                    onEvent: onEvent
                )
            }
            if let endHandler {
                Color.clear
                    .frame(height: 1)
                    .onAppear {
                        onEvent(
                            UiEvent(
                                instanceId: instanceId,
                                revision: revision,
                                nodeId: node.id,
                                eventType: .endReached,
                                handlerId: endHandler
                            )
                        )
                    }
            }
        }
    }

    @ViewBuilder
    private var emptyStateView: some View {
        let title = node.props["title"]?.stringValue ?? ""
        let message = node.props["message"]?.stringValue
        let icon = node.props["icon"]?.stringValue ?? "info"
        VStack(spacing: 6) {
            Image(systemName: SFSymbolMapper.symbol(for: icon))
                .font(.title3)
                .foregroundStyle(.secondary)
            Text(title)
                .font(.headline)
                .multilineTextAlignment(.center)
            if let message, !message.isEmpty {
                Text(message)
                    .font(.footnote)
                    .foregroundStyle(.secondary)
                    .multilineTextAlignment(.center)
            }
        }
        .frame(maxWidth: .infinity)
        .padding(8)
    }

    @ViewBuilder
    private var iconView: some View {
        let name = node.props["name"]?.stringValue ?? "info"
        let size = cgFloat(node.props["size"])
        let img = Image(systemName: SFSymbolMapper.symbol(for: name))
        if let size {
            img.font(.system(size: size))
        } else {
            img
        }
    }

    private func unsupportedView(type: String) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text("Unsupported: \(type)")
                .font(.caption)
                .foregroundStyle(.orange)
        }
        .padding(6)
        .overlay(
            RoundedRectangle(cornerRadius: 6)
                .stroke(Color.orange, lineWidth: 1)
        )
    }

    private func cgFloat(_ val: JSONValue?) -> CGFloat? {
        val?.doubleValue.map { CGFloat($0) }
    }

    private func horizontalAlignment(_ name: String?) -> HorizontalAlignment {
        switch name {
        case "center": return .center
        case "trailing": return .trailing
        default: return .leading
        }
    }

    private func verticalAlignment(_ name: String?) -> VerticalAlignment {
        switch name {
        case "top": return .top
        case "bottom": return .bottom
        default: return .center
        }
    }

    private func zAlignment(_ name: String?) -> Alignment {
        switch name {
        case "leading": return .leading
        case "trailing": return .trailing
        case "top": return .top
        case "bottom": return .bottom
        default: return .center
        }
    }
}

private struct SmushTextInputView: View {
    let node: UiNode
    let instanceId: String
    let revision: Int
    let onEvent: @Sendable (UiEvent) -> Void

    @State private var draft: String

    init(
        node: UiNode,
        instanceId: String,
        revision: Int,
        onEvent: @escaping @Sendable (UiEvent) -> Void
    ) {
        self.node = node
        self.instanceId = instanceId
        self.revision = revision
        self.onEvent = onEvent
        _draft = State(initialValue: node.props["value"]?.stringValue ?? "")
    }

    var body: some View {
        let placeholder = node.props["placeholder"]?.stringValue ?? ""
        let multiline = node.props["multiline"]?.boolValue ?? false
        let maxLength = node.props["maxLength"]?.intValue
        let externalValue = node.props["value"]?.stringValue ?? ""
        let onChangeHandler = node.props["onChange"]?.stringValue
        let onSubmitHandler = node.props["onSubmit"]?.stringValue

        TextField(placeholder, text: $draft, axis: multiline ? .vertical : .horizontal)
            .onChange(of: externalValue) { _, newValue in
                if newValue != draft {
                    draft = newValue
                }
            }
            .onChange(of: draft) { _, newValue in
                let clamped: String
                if let maxLength, newValue.count > maxLength {
                    clamped = String(newValue.prefix(maxLength))
                    draft = clamped
                } else {
                    clamped = newValue
                }
                if let onChangeHandler {
                    onEvent(
                        UiEvent(
                            instanceId: instanceId,
                            revision: revision,
                            nodeId: node.id,
                            eventType: .change,
                            handlerId: onChangeHandler,
                            payload: UiEventPayload(value: .string(clamped))
                        )
                    )
                }
            }
            .onSubmit {
                if let onSubmitHandler {
                    onEvent(
                        UiEvent(
                            instanceId: instanceId,
                            revision: revision,
                            nodeId: node.id,
                            eventType: .submit,
                            handlerId: onSubmitHandler,
                            payload: UiEventPayload(value: .string(draft))
                        )
                    )
                }
            }
    }
}

public enum SFSymbolMapper {
    private static let table: [String: String] = [
        "mic": "mic",
        "check": "checkmark",
        "close": "xmark",
        "plus": "plus",
        "minus": "minus",
        "trash": "trash",
        "gear": "gearshape",
        "back": "chevron.left",
        "forward": "chevron.right",
        "home": "house",
        "list": "list.bullet",
        "star": "star",
        "heart": "heart",
        "info": "info.circle",
        "warning": "exclamationmark.triangle",
        "error": "xmark.octagon",
        "refresh": "arrow.clockwise",
        "send": "paperplane",
        "search": "magnifyingglass",
        "play": "play.fill",
        "pause": "pause.fill",
        "stop": "stop.fill",
        "cloud": "cloud",
        "cloud-off": "icloud.slash",
        "lock": "lock",
        "unlock": "lock.open",
        "user": "person",
        "bolt": "bolt",
        "clock": "clock"
    ]

    public static func symbol(for name: String) -> String {
        table[name] ?? "questionmark.square"
    }
}

private struct CommonNodeModifier: ViewModifier {
    let props: [String: JSONValue]

    func body(content: Content) -> some View {
        let styled = applyStyle(content, style: props["style"]?.objectValue)
        let identified = applyIdentifier(styled, testId: props["testId"]?.stringValue)
        let labeled = applyAccessibilityLabel(identified, label: props["accessibilityLabel"]?.stringValue)
        return applyAccessibilityHint(labeled, hint: props["accessibilityHint"]?.stringValue)
    }

    @ViewBuilder
    private func applyIdentifier<V: View>(_ view: V, testId: String?) -> some View {
        if let testId, !testId.isEmpty {
            view.accessibilityIdentifier(testId)
        } else {
            view
        }
    }

    @ViewBuilder
    private func applyAccessibilityLabel<V: View>(_ view: V, label: String?) -> some View {
        if let label {
            view.accessibilityLabel(label)
        } else {
            view
        }
    }

    @ViewBuilder
    private func applyAccessibilityHint<V: View>(_ view: V, hint: String?) -> some View {
        if let hint {
            view.accessibilityHint(hint)
        } else {
            view
        }
    }

    @ViewBuilder
    private func applyStyle<V: View>(_ view: V, style: [String: JSONValue]?) -> some View {
        if let style {
            let fg = style["color"]?.stringValue.flatMap(resolveColor)
            let bg = style["background"]?.stringValue.flatMap(resolveColor)
            let pad = style["padding"]?.doubleValue.map { CGFloat($0) }
            let padH = style["paddingH"]?.doubleValue.map { CGFloat($0) }
            let padV = style["paddingV"]?.doubleValue.map { CGFloat($0) }
            let radius = style["cornerRadius"]?.doubleValue.map { CGFloat($0) }
            let font = resolveFont(size: style["fontSize"]?.stringValue)
            let weight = resolveFontWeight(style["fontWeight"]?.stringValue)
            let textAlign = resolveTextAlignment(style["textAlign"]?.stringValue)
            let opacity = style["opacity"]?.doubleValue

            view
                .modifier(OptionalForegroundModifier(color: fg))
                .modifier(OptionalFontModifier(font: font, weight: weight))
                .modifier(OptionalTextAlignModifier(alignment: textAlign))
                .modifier(OptionalPaddingModifier(all: pad, horizontal: padH, vertical: padV))
                .modifier(OptionalBackgroundModifier(color: bg, cornerRadius: radius))
                .modifier(OptionalOpacityModifier(opacity: opacity))
        } else {
            view
        }
    }

    private func resolveColor(_ token: String) -> Color? {
        switch token {
        case "primary": return .primary
        case "secondary", "textSecondary", "muted": return .secondary
        case "accent": return .accentColor
        case "danger": return .red
        case "success": return .green
        case "warning": return .orange
        case "text": return .primary
        case "background", "surface": return .gray.opacity(0.15)
        default:
            if token.hasPrefix("#"), (token.count == 7 || token.count == 9) {
                return Color(hexString: token)
            }
            return nil
        }
    }

    private func resolveFont(size: String?) -> Font? {
        switch size {
        case "caption": return .caption
        case "footnote": return .footnote
        case "body": return .body
        case "headline": return .headline
        case "title": return .title3
        case "largeTitle": return .title
        default: return nil
        }
    }

    private func resolveFontWeight(_ weight: String?) -> Font.Weight? {
        switch weight {
        case "regular": return .regular
        case "medium": return .medium
        case "semibold": return .semibold
        case "bold": return .bold
        default: return nil
        }
    }

    private func resolveTextAlignment(_ align: String?) -> TextAlignment? {
        switch align {
        case "leading": return .leading
        case "center": return .center
        case "trailing": return .trailing
        default: return nil
        }
    }
}

private struct OptionalForegroundModifier: ViewModifier {
    let color: Color?
    @ViewBuilder func body(content: Content) -> some View {
        if let color { content.foregroundStyle(color) } else { content }
    }
}

private struct OptionalFontModifier: ViewModifier {
    let font: Font?
    let weight: Font.Weight?
    @ViewBuilder func body(content: Content) -> some View {
        if let font, let weight {
            content.font(font).fontWeight(weight)
        } else if let font {
            content.font(font)
        } else if let weight {
            content.fontWeight(weight)
        } else {
            content
        }
    }
}

private struct OptionalTextAlignModifier: ViewModifier {
    let alignment: TextAlignment?
    @ViewBuilder func body(content: Content) -> some View {
        if let alignment { content.multilineTextAlignment(alignment) } else { content }
    }
}

private struct OptionalPaddingModifier: ViewModifier {
    let all: CGFloat?
    let horizontal: CGFloat?
    let vertical: CGFloat?
    @ViewBuilder func body(content: Content) -> some View {
        content
            .padding(.horizontal, horizontal ?? all ?? 0)
            .padding(.vertical, vertical ?? all ?? 0)
    }
}

private struct OptionalBackgroundModifier: ViewModifier {
    let color: Color?
    let cornerRadius: CGFloat?
    @ViewBuilder func body(content: Content) -> some View {
        if let color, let cornerRadius {
            content.background(color).clipShape(RoundedRectangle(cornerRadius: cornerRadius))
        } else if let color {
            content.background(color)
        } else if let cornerRadius {
            content.clipShape(RoundedRectangle(cornerRadius: cornerRadius))
        } else {
            content
        }
    }
}

private struct OptionalOpacityModifier: ViewModifier {
    let opacity: Double?
    @ViewBuilder func body(content: Content) -> some View {
        if let opacity { content.opacity(opacity) } else { content }
    }
}

private extension Color {
    init?(hexString: String) {
        let hex = String(hexString.dropFirst())
        guard let value = UInt64(hex, radix: 16) else { return nil }
        if hex.count == 6 {
            let r = Double((value >> 16) & 0xFF) / 255.0
            let g = Double((value >> 8) & 0xFF) / 255.0
            let b = Double(value & 0xFF) / 255.0
            self.init(red: r, green: g, blue: b)
        } else if hex.count == 8 {
            let r = Double((value >> 24) & 0xFF) / 255.0
            let g = Double((value >> 16) & 0xFF) / 255.0
            let b = Double((value >> 8) & 0xFF) / 255.0
            let a = Double(value & 0xFF) / 255.0
            self.init(red: r, green: g, blue: b, opacity: a)
        } else {
            return nil
        }
    }
}
