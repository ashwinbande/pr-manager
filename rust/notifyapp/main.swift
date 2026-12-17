import AppKit
import Foundation
import UserNotifications

// pr-manager-notify (Rust copy): posts ONE macOS notification as the bundled
// app (own bundle ID + icon) instead of via osascript, whose
// notifications macOS attributes to the Script Editor app.
// Title/body/PR URL arrive via environment (never argv):
// PR_MANAGER_NOTIFY_TITLE / PR_MANAGER_NOTIFY_BODY / PR_MANAGER_NOTIFY_URL.
// PR_MANAGER_NOTIFY_WAIT: seconds the send path waits for its callbacks before
// it gives up (positive number, default 5). Raise it on first run, when macOS
// shows the Allow prompt and the user needs time to click.
// Exit codes: 0 posted (or click handled), 2 authorization denied/error or timeout, 3 add failed.
// Runs a real NSApplication so LaunchServices/UserNotifications
// attribute the notification to this bundle.

let env = ProcessInfo.processInfo.environment
let title = env["PR_MANAGER_NOTIFY_TITLE"] ?? "pr-manager"
let url = env["PR_MANAGER_NOTIFY_URL"] ?? ""
let waitSeconds: Double = Double(env["PR_MANAGER_NOTIFY_WAIT"] ?? "").flatMap { $0 > 0 ? $0 : nil } ?? 5
// No env body = launched by macOS (notification click, Finder open), not
// sent by the daemon. Such a launch never posts: posting here re-notifies
// on every click and loops. The daemon never sends an empty body (Go-side
// guard skips it), so real sends always carry a non-empty body.
let body: String? = env["PR_MANAGER_NOTIFY_BODY"].flatMap {
    $0.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? nil : $0
}

// Click handler. Opens only a GitHub https URL from the notification.
final class ClickHandler: NSObject, UNUserNotificationCenterDelegate {
    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) {
        completionHandler([.banner, .list])
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        if response.actionIdentifier == UNNotificationDefaultActionIdentifier,
            let raw = response.notification.request.content.userInfo["url"] as? String,
            let link = URL(string: raw), link.scheme == "https", link.host == "github.com"
        {
            NSWorkspace.shared.open(link)
        }
        completionHandler()
        exit(0)
    }
}

let clickHandler = ClickHandler()
let app = NSApplication.shared
app.setActivationPolicy(.accessory)
UNUserNotificationCenter.current().delegate = clickHandler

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

let settingsKey = "settingsOpened"

// Send path only: saves the once-only flag, then ends the process.
func finish(_ code: Int32) -> Never {
    UserDefaults.standard.synchronize()
    exit(code)
}

// Opens the Notifications page of System Settings, at most once. The flag is
// cleared when authorization is granted.
func openSettingsOnce(_ reason: String) {
    let defaults = UserDefaults.standard
    guard !defaults.bool(forKey: settingsKey) else { return }
    defaults.set(true, forKey: settingsKey)
    let id = Bundle.main.bundleIdentifier ?? ""
    guard
        let link = URL(
            string: "x-apple.systempreferences:com.apple.Notifications-Settings.extension?id=\(id)")
    else { return }
    dbg("open settings reason=\(reason) url=\(link.absoluteString)")
    NSWorkspace.shared.open(link)
}

if let body = body {
    DispatchQueue.main.async {
        dbg("bundle=\(Bundle.main.bundleIdentifier ?? "none") path=\(Bundle.main.bundlePath)")
        let center = UNUserNotificationCenter.current()
        center.getNotificationSettings { settings in
            dbg("settings status=\(settings.authorizationStatus.rawValue) (0=notDetermined 1=denied 2=authorized 3=provisional)")
        }
        center.requestAuthorization(options: [.alert]) { granted, error in
            dbg("auth granted=\(granted) error=\(String(describing: error))")
            if error != nil || !granted {
                openSettingsOnce("not allowed")
                finish(2)
            }
            UserDefaults.standard.set(false, forKey: settingsKey)
            let content = UNMutableNotificationContent()
            content.title = title
            content.body = body
            if !url.isEmpty {
                content.userInfo["url"] = url
            }
            let request = UNNotificationRequest(
                identifier: UUID().uuidString, content: content, trigger: nil)
            center.add(request) { addError in
                dbg("add error=\(String(describing: addError))")
                finish(addError != nil ? 3 : 0)
            }
        }
        // Still undecided (the Allow prompt is open): point the user at Settings.
        DispatchQueue.main.asyncAfter(deadline: .now() + min(3, waitSeconds - 1)) {
            center.getNotificationSettings { settings in
                if settings.authorizationStatus == .notDetermined {
                    openSettingsOnce("undecided")
                }
            }
        }
        // Safety stop if neither callback fires.
        DispatchQueue.main.asyncAfter(deadline: .now() + waitSeconds) {
            finish(2)
        }
    }
} else {
    // Click launch: wait for the delegate, then stop if nothing arrives.
    DispatchQueue.main.asyncAfter(deadline: .now() + 10) {
        exit(0)
    }
}

app.run()
