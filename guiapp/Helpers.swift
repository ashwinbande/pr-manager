import AppKit

extension NSView {
    func pinToSuperview(insets: NSEdgeInsets = NSEdgeInsets(top: 0, left: 0, bottom: 0, right: 0)) {
        guard let sup = superview else { return }
        translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            leadingAnchor.constraint(equalTo: sup.leadingAnchor, constant: insets.left),
            trailingAnchor.constraint(equalTo: sup.trailingAnchor, constant: -insets.right),
            topAnchor.constraint(equalTo: sup.topAnchor, constant: insets.top),
            bottomAnchor.constraint(equalTo: sup.bottomAnchor, constant: -insets.bottom),
        ])
    }
}

func label(_ text: String, size: CGFloat, color: NSColor = .labelColor, bold: Bool = false) -> NSTextField {
    let f = NSTextField(labelWithString: text)
    f.font = bold ? .systemFont(ofSize: size, weight: .semibold) : .systemFont(ofSize: size)
    f.textColor = color
    f.maximumNumberOfLines = 0
    f.lineBreakMode = .byWordWrapping
    f.translatesAutoresizingMaskIntoConstraints = false
    return f
}

func pillField(_ text: String) -> NSTextField {
    let f = NSTextField(labelWithString: text)
    f.font = .systemFont(ofSize: 11, weight: .semibold)
    f.textColor = .labelColor
    f.drawsBackground = true
    f.backgroundColor = NSColor.secondaryLabelColor.withAlphaComponent(0.18)
    f.maximumNumberOfLines = 1
    f.translatesAutoresizingMaskIntoConstraints = false
    f.wantsLayer = true
    f.layer?.cornerRadius = 7
    f.alignment = .center
    f.setContentHuggingPriority(.required, for: .horizontal)
    f.setContentCompressionResistancePriority(.required, for: .horizontal)
    return f
}

func setPill(_ f: NSTextField, status: String) {
    let c = statusNSColor(status)
    f.stringValue = " \(statusLabel(status)) "
    f.textColor = c
    f.backgroundColor = c.withAlphaComponent(0.16)
}

func vstack(_ views: [NSView], spacing: CGFloat, insets: NSEdgeInsets) -> NSStackView {
    let s = NSStackView(views: views)
    s.orientation = .vertical
    s.alignment = .leading
    s.distribution = .fill
    s.spacing = spacing
    s.edgeInsets = insets
    s.translatesAutoresizingMaskIntoConstraints = false
    return s
}

func hstack(_ views: [NSView], spacing: CGFloat) -> NSStackView {
    let s = NSStackView(views: views)
    s.orientation = .horizontal
    s.spacing = spacing
    s.translatesAutoresizingMaskIntoConstraints = false
    return s
}

func scrollView(with doc: NSView) -> NSScrollView {
    let s = NSScrollView()
    s.documentView = doc
    s.hasVerticalScroller = true
    s.hasHorizontalScroller = false
    s.autohidesScrollers = true
    s.drawsBackground = false
    s.translatesAutoresizingMaskIntoConstraints = false
    // In a fill stack the scroll view must take all leftover space
    // (height in vertical stacks, width in horizontal ones).
    s.setContentHuggingPriority(.defaultLow, for: .vertical)
    s.setContentHuggingPriority(.defaultLow, for: .horizontal)
    s.setContentCompressionResistancePriority(.defaultLow, for: .vertical)
    s.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
    return s
}

func actionButton(_ title: String, _ sel: Selector) -> NSButton {
    let b = NSButton(title: title, target: nil, action: sel)
    b.bezelStyle = .rounded
    b.target = nil // caller sets target if needed via window/controller? set below by convention
    return b
}

func popupButton(title: String, items: [String], tagPrefix: Int) -> NSPopUpButton {
    let b = NSPopUpButton(frame: .zero, pullsDown: false)
    let placeholder = NSMenuItem(title: title, action: nil, keyEquivalent: "")
    placeholder.isEnabled = false
    b.menu?.addItem(placeholder)
    for it in items {
        if it == "—" {
            b.menu?.addItem(NSMenuItem.separator())
        } else {
            b.addItem(withTitle: it)
        }
    }
    b.translatesAutoresizingMaskIntoConstraints = false
    return b
}
