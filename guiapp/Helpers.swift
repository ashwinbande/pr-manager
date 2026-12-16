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

// MARK: - Comment body rendering (HTML -> markdown -> attributed)

private func regexGroup(_ n: Int, in match: NSTextCheckingResult, source: String) -> String {
    let r = match.range(at: n)
    guard r.location != NSNotFound else { return "" }
    return (source as NSString).substring(with: r)
}

private var regexCache: [String: NSRegularExpression] = [:]
private let fenceRegex = try? NSRegularExpression(pattern: "```[^\\n]*\\n(.*?)```", options: [.dotMatchesLineSeparators])

private func replacingRegex(_ pattern: String, in input: String,
                             options: NSRegularExpression.Options = [.caseInsensitive],
                             _ transform: (NSTextCheckingResult, String) -> String) -> String {
    let key = "\(options.rawValue)|\(pattern)"
    let re: NSRegularExpression?
    if let hit = regexCache[key] {
        re = hit
    } else {
        re = try? NSRegularExpression(pattern: pattern, options: options)
        if let re { regexCache[key] = re }
    }
    guard let re else { return input }
    let full = NSRange(input.startIndex..., in: input)
    let out = NSMutableString(string: input)
    for m in re.matches(in: input, range: full).reversed() {
        out.replaceCharacters(in: m.range, with: transform(m, input))
    }
    return out as String
}

private func stripTags(_ s: String) -> String {
    replacingRegex("<\\/?[a-zA-Z][^>]*>", in: s) { _, _ in "" }
}

private func decodeEntities(_ s: String) -> String {
    var r = s
    r = replacingRegex("&#x([0-9a-fA-F]+);", in: r, options: []) { m, src in
        guard let v = UInt32(regexGroup(1, in: m, source: src)), let sc = UnicodeScalar(v) else { return regexGroup(0, in: m, source: src) }
        return String(sc)
    }
    r = replacingRegex("&#(\\d+);", in: r, options: []) { m, src in
        guard let v = UInt32(regexGroup(1, in: m, source: src)), let sc = UnicodeScalar(v) else { return regexGroup(0, in: m, source: src) }
        return String(sc)
    }
    for (ent, rep) in [("&lt;", "<"), ("&gt;", ">"), ("&quot;", "\""), ("&apos;", "'"), ("&#39;", "'"), ("&nbsp;", " ")] {
        r = r.replacingOccurrences(of: ent, with: rep)
    }
    return r
}

private func htmlToMarkdown(_ raw: String) -> String {
    var s = raw.replacingOccurrences(of: "&amp;", with: "&")
    s = replacingRegex("<!--.*?-->", in: s, options: [.dotMatchesLineSeparators]) { _, _ in "" }
    // <pre> first: contents are literal text in a fence.
    s = replacingRegex("<pre\\b[^>]*>(.*?)</pre>", in: s, options: [.caseInsensitive, .dotMatchesLineSeparators]) { m, src in
        let inner = decodeEntities(stripTags(regexGroup(1, in: m, source: src)))
        return "\n\n```\n\(inner)\n```\n\n"
    }
    // <a href="URL">text</a> (and single-quoted href)
    for pat in ["<a\\b[^>]*\\bhref\\s*=\\s*\"([^\"]*)\"[^>]*>(.*?)</a>",
                "<a\\b[^>]*\\bhref\\s*=\\s*'([^']*)'[^>]*>(.*?)</a>"] {
        s = replacingRegex(pat, in: s, options: [.caseInsensitive, .dotMatchesLineSeparators]) { m, src in
            var url = regexGroup(1, in: m, source: src).trimmingCharacters(in: .whitespacesAndNewlines)
            url = url.replacingOccurrences(of: " ", with: "%20").replacingOccurrences(of: ")", with: "%29")
            var text = stripTags(regexGroup(2, in: m, source: src))
                .trimmingCharacters(in: .whitespacesAndNewlines)
            if text.isEmpty { text = url }
            text = text.replacingOccurrences(of: "\\", with: "\\\\")
                .replacingOccurrences(of: "[", with: "\\[").replacingOccurrences(of: "]", with: "\\]")
            return "[\(text)](\(url))"
        }
    }
    // <summary> as a bold line, <details> as spacing (Linear linkbacks).
    s = replacingRegex("<summary\\b[^>]*>(.*?)</summary>", in: s, options: [.caseInsensitive, .dotMatchesLineSeparators]) { m, src in
        var inner = stripTags(regexGroup(1, in: m, source: src))
        inner = inner.replacingOccurrences(of: "**", with: "")
        let t = inner.trimmingCharacters(in: .whitespacesAndNewlines)
        return t.isEmpty ? "\n\n" : "\n\n**\(t)**\n\n"
    }
    s = replacingRegex("<details\\b[^>]*>", in: s) { _, _ in "\n\n" }
    s = s.replacingOccurrences(of: "</details>", with: "\n\n", options: .caseInsensitive)
    // Headings as bold lines.
    s = replacingRegex("<h[1-6]\\b[^>]*>(.*?)</h[1-6]>", in: s, options: [.caseInsensitive, .dotMatchesLineSeparators]) { m, src in
        let inner = stripTags(regexGroup(1, in: m, source: src)).replacingOccurrences(of: "**", with: "")
        let t = inner.trimmingCharacters(in: .whitespacesAndNewlines)
        return t.isEmpty ? "\n\n" : "\n\n**\(t)**\n\n"
    }
    // <img alt="…"> keeps its alt text; other images drop.
    s = replacingRegex("<img\\b[^>]*\\balt\\s*=\\s*\"([^\"]*)\"[^>]*>", in: s) { m, src in regexGroup(1, in: m, source: src) }
    s = replacingRegex("<br\\s*/?>", in: s) { _, _ in "\n" }
    s = replacingRegex("<p\\b[^>]*>", in: s) { _, _ in "\n\n" }
    s = s.replacingOccurrences(of: "</p>", with: "\n\n", options: .caseInsensitive)
    s = replacingRegex("<li\\b[^>]*>", in: s) { _, _ in "\n- " }
    s = replacingRegex("</li\\s*>", in: s) { _, _ in "\n" }
    s = replacingRegex("<(ul|ol)\\b[^>]*>", in: s) { _, _ in "\n\n" }
    s = replacingRegex("</(ul|ol)\\s*>", in: s) { _, _ in "\n\n" }
    s = replacingRegex("<(strong|b)\\b[^>]*>", in: s) { _, _ in "**" }
    s = replacingRegex("</(strong|b)\\s*>", in: s) { _, _ in "**" }
    s = replacingRegex("<(em|i)\\b[^>]*>", in: s) { _, _ in "*" }
    s = replacingRegex("</(em|i)\\s*>", in: s) { _, _ in "*" }
    s = replacingRegex("<code\\b[^>]*>", in: s) { _, _ in "`" }
    s = replacingRegex("</code\\s*>", in: s) { _, _ in "`" }
    s = replacingRegex("<blockquote\\b[^>]*>", in: s) { _, _ in "\n\n> " }
    s = s.replacingOccurrences(of: "</blockquote>", with: "\n\n", options: .caseInsensitive)
    // Autolinks <https://…> / <a@b> become bare text, not stripped tags.
    s = replacingRegex("<((?:https?|ftp)://[^>\\s]+)>", in: s, options: []) { m, src in regexGroup(1, in: m, source: src) }
    s = replacingRegex("<([A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,})>", in: s, options: []) { m, src in regexGroup(1, in: m, source: src) }
    s = stripTags(s)
    s = decodeEntities(s)
    s = replacingRegex("\\n{3,}", in: s, options: []) { _, _ in "\n\n" }
    return s.trimmingCharacters(in: .whitespacesAndNewlines)
}

private func attributedSegment(_ md: String) -> NSAttributedString {
    // Headings -> bold (inline parser would otherwise keep the #'s).
    var seg = replacingRegex("^#{1,6}\\s+(.+?)\\s*$", in: md, options: [.anchorsMatchLines]) { m, src in
        var t = regexGroup(1, in: m, source: src).trimmingCharacters(in: .whitespaces)
        while t.hasSuffix("#") { t = String(t.dropLast()).trimmingCharacters(in: .whitespaces) }
        return "**\(t)**"
    }
    seg = seg.trimmingCharacters(in: .whitespacesAndNewlines)
    guard !seg.isEmpty, let parsed = try? AttributedString(
        markdown: seg, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
    else {
        return NSAttributedString(string: seg, attributes: [
            .font: NSFont.systemFont(ofSize: 13), .foregroundColor: NSColor.labelColor])
    }
    let out = NSMutableAttributedString()
    for run in parsed.runs {
        let text = String(parsed[run.range].characters)
        guard !text.isEmpty else { continue }
        // Raw bits: emphasized=1, strong=2, code=4, strikethrough=32.
        let raw = (run.inlinePresentationIntent ?? []).rawValue
        let strong = raw & 2 != 0
        let font: NSFont
        if raw & 4 != 0 {
            font = NSFont.monospacedSystemFont(ofSize: 13, weight: strong ? .semibold : .regular)
        } else {
            font = NSFont.systemFont(ofSize: 13, weight: strong ? .semibold : .regular)
        }
        var attrs: [NSAttributedString.Key: Any] = [.font: font]
        if let link = run.link {
            attrs[.link] = link
            attrs[.foregroundColor] = NSColor.systemBlue
            attrs[.underlineStyle] = NSUnderlineStyle.single.rawValue
        } else {
            attrs[.foregroundColor] = NSColor.labelColor
        }
        if raw & 32 != 0 {
            attrs[.strikethroughStyle] = NSUnderlineStyle.single.rawValue
        }
        out.append(NSAttributedString(string: text, attributes: attrs))
    }
    return out
}

private var attributedCache: [String: NSAttributedString] = [:]

func clearAttributedCache() {
    attributedCache.removeAll(keepingCapacity: true)
}

func attributedCommentBodyCached(_ body: String) -> NSAttributedString {
    if let hit = attributedCache[body] { return hit }
    let made = attributedCommentBody(body)
    if attributedCache.count > 32 { attributedCache.removeAll(keepingCapacity: true) }
    attributedCache[body] = made
    return made
}

func attributedCommentBody(_ body: String) -> NSAttributedString {
    let plain: [NSAttributedString.Key: Any] = [
        .font: NSFont.systemFont(ofSize: 13), .foregroundColor: NSColor.labelColor]
    let md = htmlToMarkdown(body)
    if md.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
        // Never let a body vanish (e.g. tag-only bodies).
        return NSAttributedString(string: body, attributes: plain)
    }
    // Split fenced code so line breaks survive (inline parser joins them).
    var segments: [(code: Bool, text: String)] = []
    var rest = md
    let fence = fenceRegex
    while let re = fence, let m = re.firstMatch(in: rest, range: NSRange(rest.startIndex..., in: rest)) {
        let before = String(rest[..<Range(m.range, in: rest)!.lowerBound])
        if !before.isEmpty { segments.append((false, before)) }
        segments.append((true, regexGroup(1, in: m, source: rest)))
        rest = String(rest[Range(m.range, in: rest)!.upperBound...])
    }
    if !rest.isEmpty || segments.isEmpty { segments.append((false, rest)) }

    let out = NSMutableAttributedString()
    for (i, seg) in segments.enumerated() {
        if i > 0 {
            out.append(NSAttributedString(string: "\n\n", attributes: plain))
        }
        if seg.code {
            let text = seg.text.hasSuffix("\n") ? String(seg.text.dropLast()) : seg.text
            out.append(NSAttributedString(string: text, attributes: [
                .font: NSFont.monospacedSystemFont(ofSize: 13, weight: .regular),
                .foregroundColor: NSColor.labelColor]))
        } else {
            out.append(attributedSegment(seg.text))
        }
    }
    if out.string.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
        return NSAttributedString(string: md, attributes: plain)
    }
    return out
}

// Height of a rich body at a label width. boundingRect under-reads
// NSTextField line height, so scale up (measured: unscaled clips).
// Uses the uncached parse: height passes touch every row, and the
// cache would retain all of them.
func richTextHeight(_ body: String, width: CGFloat) -> CGFloat {
    if body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty { return 0 }
    let attr = attributedCommentBody(body)
    return ceil(attr.boundingRect(with: NSSize(width: max(10, width), height: 10000), options: [.usesLineFragmentOrigin]).height * 1.18) + 4
}

func richBodyLabel(_ body: String) -> NSTextField {
    let f = NSTextField(labelWithAttributedString: attributedCommentBodyCached(body))
    f.maximumNumberOfLines = 0
    f.lineBreakMode = .byWordWrapping
    f.isSelectable = true
    f.isEditable = false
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
