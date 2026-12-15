import AppKit

// Helpers shared by controller code.

func parseISO(_ s: String?) -> Date? {
    guard let s else { return nil }
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    if let d = f.date(from: s) { return d }
    f.formatOptions = [.withInternetDateTime]
    return f.date(from: s)
}

func ageString(_ s: String?) -> String {
    guard let d = parseISO(s) else { return s ?? "—" }
    let mins = Int(Date().timeIntervalSince(d) / 60)
    if mins < 1 { return "just now" }
    if mins < 60 { return "\(mins)m ago" }
    let h = mins / 60
    if h < 48 { return "\(h)h ago" }
    return "\(h / 24)d ago"
}

func fmtDate(_ s: String?) -> String {
    guard let d = parseISO(s) else { return s ?? "—" }
    let f = DateFormatter()
    f.dateFormat = "yyyy-MM-dd HH:mm"
    return f.string(from: d)
}

func statusNSColor(_ status: String) -> NSColor {
    switch status {
    case "ready_to_merge": return .systemGreen
    case "approved": return .systemTeal
    case "ci_failed", "conflict", "changes_requested": return .systemRed
    case "ci_pending": return .systemYellow
    case "awaiting_review": return .systemBlue
    case "self_review": return .systemOrange
    case "merged": return .systemPurple
    default: return .secondaryLabelColor
    }
}

func statusLabel(_ status: String) -> String {
    status.replacingOccurrences(of: "_", with: " ").capitalized
}

func ciGlyph(_ cat: String?) -> (String, NSColor) {
    switch cat {
    case "green": return ("✓", .systemGreen)
    case "failed": return ("✗", .systemRed)
    case "ci_pending", "pending": return ("◷", .systemYellow)
    default: return ("•", .secondaryLabelColor)
    }
}

let app = NSApplication.shared
let delegate = AppDelegate()
app.delegate = delegate
app.setActivationPolicy(.regular)
app.run()

final class AppDelegate: NSObject, NSApplicationDelegate {
    var controller: MainController?

    func applicationDidFinishLaunching(_ notification: Notification) {
        let c = MainController()
        controller = c
        c.buildWindow()
        c.vm.start()
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }
}
