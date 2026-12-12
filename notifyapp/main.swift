import AppKit
import Foundation
import UserNotifications

// pr-manager-notify: posts ONE macOS notification as the bundled
// app (own bundle ID + icon) instead of via osascript, whose
// notifications macOS attributes to the Script Editor app.
// Title/body arrive via environment (never argv):
// PR_MANAGER_NOTIFY_TITLE / PR_MANAGER_NOTIFY_BODY.
// Exit codes: 0 posted, 2 authorization denied/error, 3 add failed.
// Runs a real NSApplication so LaunchServices/UserNotifications
// attribute the notification to this bundle.

let env = ProcessInfo.processInfo.environment
let title = env["PR_MANAGER_NOTIFY_TITLE"] ?? "pr-manager"
// No env body = launched by macOS (notification response, Finder
// open), not sent by the daemon. Exit 0, post nothing: posting
// here re-notifies on every click and loops. The daemon never
// sends an empty body (Go-side guard skips it), so real sends
// always carry a non-empty body.
guard let body = env["PR_MANAGER_NOTIFY_BODY"],
    !body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
else { exit(0) }

let app = NSApplication.shared
app.setActivationPolicy(.accessory)

func dbg(_ msg: String) {
    guard let path = env["PR_MANAGER_NOTIFY_LOG"] else { return }
    if let fh = FileHandle(forWritingAtPath: path) {
        fh.seekToEndOfFile()
        fh.write("\(msg)\n".data(using: .utf8)!)
        try? fh.close()
    } else {
        try? "\(msg)\n".write(toFile: path, atomically: false, encoding: .utf8)
    }
}

DispatchQueue.main.async {
    dbg("bundle=\(Bundle.main.bundleIdentifier ?? "none") path=\(Bundle.main.bundlePath)")
    let center = UNUserNotificationCenter.current()
    center.getNotificationSettings { settings in
        dbg("settings status=\(settings.authorizationStatus.rawValue) (0=notDetermined 1=denied 2=authorized 3=provisional)")
    }
    center.requestAuthorization(options: [.alert]) { granted, error in
        dbg("auth granted=\(granted) error=\(String(describing: error))")
        if error != nil || !granted {
            exit(2)
        }
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        let request = UNNotificationRequest(
            identifier: UUID().uuidString, content: content, trigger: nil)
        center.add(request) { addError in
            dbg("add error=\(String(describing: addError))")
            exit(addError != nil ? 3 : 0)
        }
    }
    // Safety stop if neither callback fires.
    DispatchQueue.main.asyncAfter(deadline: .now() + 5) {
        exit(2)
    }
}

app.run()
