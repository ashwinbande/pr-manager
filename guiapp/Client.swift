import Foundation

enum ClientError: LocalizedError {
    case binaryNotFound
    case processFailed(String)
    var errorDescription: String? {
        switch self {
        case .binaryNotFound:
            return "pr-manager binary not found.\nLooked for: $PR_MANAGER_BIN, sibling of this app, ~/.local/bin/pr-manager, PATH.\nSet PR_MANAGER_BIN to fix."
        case .processFailed(let m): return m
        }
    }
}

/// Runs the Go `pr-manager` CLI as a short-lived subprocess.
/// No shell string interpolation: every argument travels as its own argv entry.
/// Comment/approve bodies travel via a temp --body-file, never argv (CLI rule).
struct Client: Sendable {
    let binary: URL?

    init() {
        binary = Client.locateBinary()
    }

    static func locateBinary() -> URL? {
        let fm = FileManager.default
        var candidates: [String] = []
        if let env = ProcessInfo.processInfo.environment["PR_MANAGER_BIN"], !env.isEmpty {
            candidates.append(env)
        }
        // Sibling of the .app bundle: <dir>/pr-manager-gui.app/Contents/MacOS/<bin>
        // -> <dir>/pr-manager
        let bundle = Bundle.main.bundleURL
        candidates.append(bundle.deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("pr-manager").path)
        candidates.append(bundle.deletingLastPathComponent().appendingPathComponent("pr-manager").path)
        candidates.append((NSHomeDirectory() as NSString).appendingPathComponent(".local/bin/pr-manager"))
        candidates.append("/opt/homebrew/bin/pr-manager")
        candidates.append("/usr/local/bin/pr-manager")
        for c in candidates where fm.isExecutableFile(atPath: c) {
            return URL(fileURLWithPath: c)
        }
        // PATH lookup (GUI apps inherit a minimal PATH; check common dirs).
        for dir in (ProcessInfo.processInfo.environment["PATH"] ?? "").split(separator: ":") {
            let p = "\(dir)/pr-manager"
            if fm.isExecutableFile(atPath: p) { return URL(fileURLWithPath: p) }
        }
        return nil
    }

    var configDir: String? { ProcessInfo.processInfo.environment["PR_MANAGER_CONFIG_DIR"] }

    /// Runs `pr-manager <args> --json`, decodes the envelope.
    func run<T: Decodable>(_ type: T.Type, args: [String]) throws -> T {
        guard let binary else { throw ClientError.binaryNotFound }
        var argv = args
        if let cd = configDir, !cd.isEmpty {
            argv += ["--config-dir", cd]
        }
        argv += ["--json"]
        let p = Process()
        p.executableURL = binary
        p.arguments = argv
        // GUI apps launched from Finder inherit a minimal PATH
        // (/usr/bin:/bin:...) without Homebrew, so `gh` (which the
        // CLI execs for comments/diff) is not found. Append the
        // standard locations to the child PATH.
        var environ = ProcessInfo.processInfo.environment
        let pathNow = environ["PATH"] ?? ""
        let extraDirs = "/opt/homebrew/bin:/usr/local/bin"
        if !pathNow.split(separator: ":").contains("/opt/homebrew/bin") {
            environ["PATH"] = pathNow.isEmpty ? extraDirs + ":/usr/bin:/bin" : pathNow + ":" + extraDirs
        }
        p.environment = environ
        let outPipe = Pipe()
        let errPipe = Pipe()
        p.standardOutput = outPipe
        p.standardError = errPipe
        try p.run()
        // Read both pipes concurrently: sequential reads deadlock
        // if the child fills the stderr pipe while we block on
        // stdout (and vice versa).
        let outData = NSMutableData()
        let errData = NSMutableData()
        let group = DispatchGroup()
        group.enter()
        DispatchQueue.global().async {
            outData.append(outPipe.fileHandleForReading.readDataToEndOfFile())
            group.leave()
        }
        group.enter()
        DispatchQueue.global().async {
            errData.append(errPipe.fileHandleForReading.readDataToEndOfFile())
            group.leave()
        }
        group.wait()
        p.waitUntilExit()
        let data = Data(outData)
        let errBytes = Data(errData)
        let dec = JSONDecoder()
        // On failure the CLI prints its JSON envelope to stderr
        // with empty stdout (exit 3). Decode from whichever pipe
        // carried the envelope so alerts show the clean message.
        let payload = data.isEmpty ? errBytes : data
        guard let env = try? dec.decode(Envelope<T>.self, from: payload) else {
            if data.isEmpty {
                let e = String(data: errBytes, encoding: .utf8) ?? ""
                throw ClientError.processFailed("pr-manager \(args.joined(separator: " ")) produced no output (exit \(p.terminationStatus)).\(e.isEmpty ? "" : "\n" + e)")
            }
            let s = String(data: data, encoding: .utf8) ?? ""
            throw ClientError.processFailed("Could not decode pr-manager output.\n\(String(s.prefix(800)))")
        }
        if !env.ok {
            var msg = env.error?.message ?? "pr-manager failed (exit \(p.terminationStatus))"
            if let h = env.error?.hint, !h.isEmpty { msg += "\nHint: \(h)" }
            if let c = env.error?.code, !c.isEmpty { msg += "\n[\(c)]" }
            throw ClientError.processFailed(msg)
        }
        guard let d = env.data else {
            throw ClientError.processFailed("pr-manager returned ok with no data.")
        }
        return d
    }

    func runVoid(args: [String]) throws {
        let _: [String: String] = try run([String: String].self, args: args)
    }

    /// Fire-and-forget for commands whose --json data shape we don't model
    /// (approve/merge/comment replies return small objects; SuccessData is lenient).
    struct AnyData: Decodable {}

    func runAny(args: [String]) throws {
        // Decode envelope with a permissive payload: reuse run<T> with a
        // struct that ignores all keys by trying EmptyPayload first.
        _ = try run(EmptyPayload.self, args: args)
    }

    struct EmptyPayload: Decodable {}

    // MARK: - High-level calls

    func list() throws -> ListData { try run(ListData.self, args: ["pr", "list"]) }
    func show(_ ref: String) throws -> ShowData { try run(ShowData.self, args: ["pr", "show", ref]) }
    func diff(_ ref: String) throws -> DiffData { try run(DiffData.self, args: ["pr", "diff", ref]) }
    func comments(_ ref: String) throws -> CommentsData { try run(CommentsData.self, args: ["pr", "comments", ref]) }
    func daemonStatus() throws -> DaemonStatusMini { try run(DaemonStatusMini.self, args: ["daemon", "status"]) }
    func notifications() throws -> NotificationsData { try run(NotificationsData.self, args: ["notifications", "list"]) }

    func openPR(_ ref: String) throws { try runAny(args: ["pr", "open", ref]) }
    func markSelfReviewed(_ ref: String, unset: Bool) throws {
        try runAny(args: ["pr", "mark", "self-reviewed", ref] + (unset ? ["--unset"] : []))
    }
    func markTeamAsked(_ ref: String) throws { try runAny(args: ["pr", "mark", "team-asked", ref]) }
    func snooze(_ ref: String, duration: String) throws { try runAny(args: ["pr", "snooze", ref, "--for", duration]) }
    func unsnooze(_ ref: String) throws { try runAny(args: ["pr", "unsnooze", ref]) }
    func rerequest(_ ref: String) throws { try runAny(args: ["pr", "re-request", ref]) }
    func approve(_ ref: String, body: String?) throws {
        var a = ["pr", "approve", ref]
        if let body, !body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            a += ["--body-file", try writeTempBody(body)]
        }
        try runAny(args: a)
    }
    func merge(_ ref: String) throws { try runAny(args: ["pr", "merge", ref, "--yes"]) }
    /// Queue a named custom action for a PR row. Daemon runs it in the
    /// background; daemon-down refuses (exit via envelope error).
    /// confirm:true actions need --yes or CLI exits 4 confirmation_required
    /// with the rendered command in the hint — GUI confirms first.
    func runAction(_ ref: String, name: String, confirmed: Bool) throws -> ActionRunReceipt {
        var a = ["pr", "run-action", ref, name]
        if confirmed { a += ["--yes"] }
        return try run(ActionRunReceipt.self, args: a)
    }
    func comment(_ ref: String, body: String) throws {
        try runAny(args: ["pr", "comment", ref, "--body-file", try writeTempBody(body)])
    }
    func reply(_ ref: String, thread: String, body: String) throws {
        try runAny(args: ["pr", "reply", ref, "--thread", thread, "--body-file", try writeTempBody(body)])
    }

    /// Daemon poll: prefer the CLI subcommand; fall back to SIGUSR1 to the pid
    /// in daemon.pid (older installed binaries lack `daemon poll`).
    func pollDaemon(configDirOverride: String?) throws {
        do {
            try runAny(args: ["daemon", "poll"])
            return
        } catch {
            // Fall through to signal.
        }
        let dir = configDirOverride ?? configDir ?? ((NSHomeDirectory() as NSString).appendingPathComponent(".config/pr-manager"))
        let pidPath = (dir as NSString).appendingPathComponent("daemon.pid")
        guard let txt = try? String(contentsOfFile: pidPath, encoding: .utf8),
              let pid = Int32(txt.trimmingCharacters(in: .whitespacesAndNewlines)) else {
            throw ClientError.processFailed("Daemon poll failed and no daemon.pid found at \(pidPath).")
        }
        if kill(pid, SIGUSR1) != 0 {
            throw ClientError.processFailed("SIGUSR1 to daemon pid \(pid) failed: \(String(cString: strerror(errno)))")
        }
    }

    private func writeTempBody(_ body: String) throws -> String {
        let url = FileManager.default.temporaryDirectory
            .appendingPathComponent("pr-manager-gui-\(UUID().uuidString).txt")
        try body.write(to: url, atomically: true, encoding: .utf8)
        return url.path
    }
}
