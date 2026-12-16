import Foundation

// Decodes the pr-manager --json envelope shapes (schema_version 1).
// All fields optional-tolerant: the Go side omits zero values in places.

struct Envelope<T: Decodable>: Decodable {
    let ok: Bool
    let data: T?
    let error: APIError?
}

struct APIError: Decodable {
    let code: String?
    let message: String?
    let hint: String?
}

struct Freshness: Decodable {
    let generatedAt: String?
    let pollError: String?
    let stale: Bool?
    let pollIntervalSeconds: Int?
    enum CodingKeys: String, CodingKey {
        case generatedAt = "generated_at"
        case pollError = "poll_error"
        case stale
        case pollIntervalSeconds = "poll_interval_seconds"
    }
}

struct PRRef: Decodable, Identifiable, Hashable {
    let url: String
    let number: Int
    let title: String
    let repo: String
    let feature: String
    let status: String
    let ciCategory: String?
    let snapshotPresent: Bool?
    let unresolvedCount: Int?
    let stack: Int?
    let stackTotal: Int?
    let blockedBy: Int?
    let stackBlocked: Bool?
    let blockingPRs: [Int]?
    let reviewers: [String]?
    let selfReviewedAt: String?
    let teamAskedAt: String?
    let snoozed: Bool?
    let snoozedUntil: String?
    let waitingSince: String?
    var id: String { url }
    var ref: String { "\(repo)#\(number)" }
    enum CodingKeys: String, CodingKey {
        case url, number, title, repo, feature, status
        case ciCategory = "ci_category"
        case snapshotPresent = "snapshot_present"
        case unresolvedCount = "unresolved_count"
        case stack, stackTotal = "stack_total"
        case blockedBy = "blocked_by"
        case stackBlocked = "stack_blocked"
        case blockingPRs = "blocking_prs"
        case reviewers
        case selfReviewedAt = "self_reviewed_at"
        case teamAskedAt = "team_asked_at"
        case snoozed
        case snoozedUntil = "snoozed_until"
        case waitingSince = "waiting_since"
    }
}

struct RepoGroup: Decodable {
    let repo: String
    let prs: [PRRef]
    let prCount: Int?
    let openCount: Int?
    let worstStatus: String?
    enum CodingKeys: String, CodingKey {
        case repo, prs
        case prCount = "pr_count"
        case openCount = "open_count"
        case worstStatus = "worst_status"
    }
}

struct Feature: Decodable, Identifiable {
    let name: String
    let archived: Bool?
    let done: Bool?
    let prCount: Int?
    let openCount: Int?
    let worstStatus: String?
    let statusCounts: [String: Int]?
    let repos: [RepoGroup]
    var id: String { name }
    var allPRs: [PRRef] { repos.flatMap(\.prs) }
    enum CodingKeys: String, CodingKey {
        case name, archived, done, repos
        case prCount = "pr_count"
        case openCount = "open_count"
        case worstStatus = "worst_status"
        case statusCounts = "status_counts"
    }
}

struct ListData: Decodable {
    let features: [Feature]
    let freshness: Freshness?
}

// MARK: - pr show

struct Check: Decodable, Identifiable {
    let name: String?
    let category: String?
    let kind: String?
    let status: String?
    let conclusion: String?
    var id: String { (name ?? "") + (kind ?? "") + (status ?? "") }
}

struct Review: Decodable, Identifiable {
    let authorLogin: String?
    let state: String?
    let submittedAt: String?
    let changesRequested: Bool?
    var id: String { (authorLogin ?? "") + (submittedAt ?? "") + (state ?? "") }
    enum CodingKeys: String, CodingKey {
        case authorLogin = "author_login"
        case state
        case submittedAt = "submitted_at"
        case changesRequested = "changes_requested"
    }
}

struct ReviewRequest: Decodable {
    let kind: String?
    let login: String?
    let slug: String?
    var label: String {
        let name = login ?? slug ?? ""
        if (kind ?? "").lowercased() == "user" { return name.isEmpty ? (kind ?? "") : name }
        return [kind ?? "", name].filter { !$0.isEmpty }.joined(separator: " ")
    }
}

struct Snapshot: Decodable {
    let state: String?
    let isDraft: Bool?
    let mergeable: String?
    let reviewDecision: String?
    let baseRefName: String?
    let headRefName: String?
    let updatedAt: String?
    let additions: Int?
    let deletions: Int?
    let changedFiles: Int?
    let ciCategory: String?
    let failingChecks: [String]?
    let checks: [Check]?
    let latestReviews: [Review]?
    let reviewRequests: [ReviewRequest]?
    let unresolvedCount: Int?
    enum CodingKeys: String, CodingKey {
        case state, mergeable
        case isDraft = "is_draft"
        case reviewDecision = "review_decision"
        case baseRefName = "base_ref_name"
        case headRefName = "head_ref_name"
        case updatedAt = "updated_at"
        case additions, deletions
        case changedFiles = "changed_files"
        case ciCategory = "ci_category"
        case failingChecks = "failing_checks"
        case checks
        case latestReviews = "latest_reviews"
        case reviewRequests = "review_requests"
        case unresolvedCount = "unresolved_count"
    }
}

struct Derivation: Decodable {
    let status: String?
    let ciCategory: String?
    let requireCI: Bool?
    let reviewDecision: String?
    let approved: Bool?
    let effectiveChangesRequested: Bool?
    let changesRequestedBypassed: Bool?
    let crReviewers: [String]?
    let persistedCRReviewers: [String]?
    let ready: Bool?
    let conflicting: Bool?
    let stackBlocked: Bool?
    let blockingPRs: [Int]?
    let failingChecks: [String]?
    enum CodingKeys: String, CodingKey {
        case status, approved, ready, conflicting
        case ciCategory = "ci_category"
        case requireCI = "require_ci"
        case reviewDecision = "review_decision"
        case effectiveChangesRequested = "effective_changes_requested"
        case changesRequestedBypassed = "changes_requested_bypassed"
        case crReviewers = "cr_reviewers"
        case persistedCRReviewers = "persisted_cr_reviewers"
        case stackBlocked = "stack_blocked"
        case blockingPRs = "blocking_prs"
        case failingChecks = "failing_checks"
    }
}

struct StackNeighbor: Decodable {
    let number: Int?
    let title: String?
    let stack: Int?
    let status: String?
}

struct StackNeighbors: Decodable {
    let lower: StackNeighbor?
    let higher: StackNeighbor?
}

struct ShowData: Decodable {
    let url: String
    let number: Int
    let title: String
    let repo: String
    let feature: String
    let status: String
    let snapshotPresent: Bool?
    let stack: Int?
    let stackTotal: Int?
    let selfReviewedAt: String?
    let teamAskedAt: String?
    let snoozed: Bool?
    let snoozedUntil: String?
    let waitingSince: String?
    let snapshot: Snapshot?
    let derivation: Derivation?
    let stackNeighbors: StackNeighbors?
    let freshness: Freshness?
    let actions: ActionsViewData?
    var ref: String { "\(repo)#\(number)" }
    enum CodingKeys: String, CodingKey {
        case url, number, title, repo, feature, status, snapshot, derivation, freshness
        case snapshotPresent = "snapshot_present"
        case stack, stackTotal = "stack_total"
        case selfReviewedAt = "self_reviewed_at"
        case teamAskedAt = "team_asked_at"
        case snoozed
        case snoozedUntil = "snoozed_until"
        case waitingSince = "waiting_since"
        case stackNeighbors = "stack_neighbors"
        case actions
    }
}

// MARK: - custom actions (pr show data.actions; internal/core ActionListEntry)
// No per-action key binding exists in config (ActionConfig has no key
// field); TUI `u` opens a picker menu, then j/k + Enter runs one.

struct CustomAction: Decodable, Identifiable {
    let name: String?
    let level: String?
    let on: String?
    let confirm: Bool?
    let kind: String?
    let command: String?
    let notifyTitle: String?
    let notifyBody: String?
    let timeoutSeconds: Int?
    var id: String { name ?? "" }
    var preview: String {
        if kind == "notify" {
            return [notifyTitle, notifyBody].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: "\n")
        }
        return command ?? ""
    }
    enum CodingKeys: String, CodingKey {
        case name, level, on, confirm, kind, command
        case notifyTitle = "notify_title"
        case notifyBody = "notify_body"
        case timeoutSeconds = "timeout_seconds"
    }
}

struct ActionsViewData: Decodable {
    let scope: String?
    let feature: String?
    let url: String?
    let actions: [CustomAction]?
}

// MARK: - pr run-action receipt (internal/core ActionRunReceipt)

struct ActionRunReceipt: Decodable {
    let action: String?
    let level: String?
    let prURL: String?
    let feature: String?
    let queued: Bool?
    let outcome: String?
    let varName: String?
    enum CodingKeys: String, CodingKey {
        case action, level, feature, queued, outcome
        case prURL = "pr_url"
        case varName = "var"
    }
}

// MARK: - diff

struct DiffData: Decodable {
    let patch: String?
    let additions: Int?
    let deletions: Int?
    let files: Int?
}

// MARK: - comments

struct ReplyItem: Decodable, Identifiable {
    let id: String?
    let author: String?
    let body: String?
    let createdAt: String?
    let url: String?
    enum CodingKeys: String, CodingKey {
        case id, author, body, url
        case createdAt = "created_at"
    }
}

struct CommentItem: Decodable, Identifiable {
    let kind: String?
    let id: String?
    let author: String?
    let body: String?
    let createdAt: String?
    let url: String?
    let state: String?
    let threadId: String?
    let path: String?
    let resolved: Bool?
    let replies: [ReplyItem]?
    var resolvedThread: Bool { resolved ?? false }
    enum CodingKeys: String, CodingKey {
        case kind, id, author, body, url, state, path, resolved, replies
        case createdAt = "created_at"
        case threadId = "thread_id"
    }
}

struct CommentsData: Decodable {
    let items: [CommentItem]?
    let unresolvedThreads: Int?
    enum CodingKeys: String, CodingKey {
        case items
        case unresolvedThreads = "unresolved_threads"
    }
}

// MARK: - notifications list (issue #29 data; mirrors internal/core Notification)

struct NotificationItem: Decodable {
    let timestamp: String?
    let title: String?
    let body: String?
    let prURL: String?
    let feature: String?
    let source: String?
    let action: String?
    let event: String?
    let scope: String?
    let schedule: String?
    let via: String?
    enum CodingKeys: String, CodingKey {
        case timestamp, title, body, feature, source, action, event, scope, schedule, via
        case prURL = "pr_url"
    }
}

struct NotificationsData: Decodable {
    let notifications: [NotificationItem]?
    let historyDays: Int?
    enum CodingKeys: String, CodingKey {
        case notifications
        case historyDays = "history_days"
    }
}

struct DaemonStatusMini: Decodable {
    let running: Bool?
    let loaded: Bool?
    let lastPollAt: String?
    let pollError: String?
    let pidFilePid: Int?
    enum CodingKeys: String, CodingKey {
        case running, loaded
        case lastPollAt = "last_poll_at"
        case pollError = "poll_error"
        case pidFilePid = "pid_file_pid"
    }
}
