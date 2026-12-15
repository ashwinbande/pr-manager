import Foundation

enum DetailTab: Int { case overview = 0, diff, comments }

/// AppKit-era view model: plain class, `onChange` fired on the main queue.
final class ViewModel {
    let client = Client()
    var onChange: (() -> Void)?

    var features: [Feature] = []
    var freshness: Freshness?
    var daemon: DaemonStatusMini?
    var selectedFeature: String? // nil = All
    var selectedPR: PRRef?
    var detail: ShowData?
    var detailTab: DetailTab = .overview
    var diff: DiffData?
    var comments: CommentsData?
    var loading = false
    var detailLoading = false
    var errorMessage: String?
    var notice: String?
    var search = ""

    private var timer: Timer?

    var binaryFound: Bool { client.binary != nil }

    func main(_ work: @escaping () -> Void) {
        if Thread.isMainThread { work() } else { DispatchQueue.main.async(execute: work) }
    }

    func fire() { main { self.onChange?() } }

    func start() {
        reload()
        timer?.invalidate()
        timer = Timer.scheduledTimer(withTimeInterval: 30, repeats: true) { [weak self] _ in
            self?.reload(quiet: true)
        }
    }

    var allPRs: [PRRef] {
        let src = selectedFeature == nil ? features : features.filter { $0.name == selectedFeature }
        return src.flatMap(\.allPRs)
    }

    var filteredPRs: [PRRef] {
        let q = search.trimmingCharacters(in: .whitespaces).lowercased()
        guard !q.isEmpty else { return allPRs }
        return allPRs.filter {
            $0.title.lowercased().contains(q)
                || $0.ref.lowercased().contains(q)
                || $0.repo.lowercased().contains(q)
                || $0.feature.lowercased().contains(q)
                || $0.status.lowercased().contains(q)
        }
    }

    var readyCount: Int { features.reduce(0) { $0 + ($1.statusCounts?["ready_to_merge"] ?? 0) } }
    var blockedCount: Int { features.flatMap(\.allPRs).filter { $0.stackBlocked == true }.count }
    var totalCount: Int { features.reduce(0) { $0 + ($1.prCount ?? $1.allPRs.count) } }

    func reload(quiet: Bool = false) {
        if !quiet { loading = true; fire() }
        let client = self.client
        DispatchQueue.global(qos: .userInitiated).async {
            let result = Result { try client.list() }
            let daemonResult = Result { try client.daemonStatus() }
            self.main {
                if !quiet { self.loading = false }
                switch result {
                case .success(let d):
                    self.features = d.features
                    self.freshness = d.freshness
                    if let sel = self.selectedPR,
                       let m = d.features.flatMap(\.allPRs).first(where: { $0.url == sel.url }) {
                        self.selectedPR = m
                    }
                case .failure(let e):
                    if !quiet { self.errorMessage = Self.describe(e) }
                }
                if case .success(let s) = daemonResult { self.daemon = s }
                self.fire()
            }
        }
    }

    static func describe(_ e: Error) -> String {
        (e as? LocalizedError)?.errorDescription ?? e.localizedDescription
    }

    func selectPR(_ pr: PRRef) {
        selectedPR = pr
        detail = nil; diff = nil; comments = nil; detailTab = .overview
        loadDetail()
        fire()
    }

    func loadDetail() {
        guard let pr = selectedPR else { return }
        let ref = pr.ref
        let client = self.client
        detailLoading = true; fire()
        DispatchQueue.global(qos: .userInitiated).async {
            let r = Result { try client.show(ref) }
            self.main {
                self.detailLoading = false
                switch r {
                case .success(let d): self.detail = d
                case .failure(let e): self.errorMessage = Self.describe(e)
                }
                self.fire()
            }
        }
    }

    func loadDiff() {
        guard let pr = selectedPR, diff == nil else { return }
        let ref = pr.ref
        let client = self.client
        DispatchQueue.global(qos: .userInitiated).async {
            let r = Result { try client.diff(ref) }
            self.main {
                switch r {
                case .success(let d): self.diff = d
                case .failure(let e): self.errorMessage = Self.describe(e)
                }
                self.fire()
            }
        }
    }

    func loadComments() {
        guard let pr = selectedPR, comments == nil else { return }
        let ref = pr.ref
        let client = self.client
        DispatchQueue.global(qos: .userInitiated).async {
            let r = Result { try client.comments(ref) }
            self.main {
                switch r {
                case .success(let d): self.comments = d
                case .failure(let e): self.errorMessage = Self.describe(e)
                }
                self.fire()
            }
        }
    }

    func perform(_ label: String, _ work: @escaping (Client) throws -> Void) {
        guard let pr = selectedPR else { return }
        let ref = pr.ref
        let client = self.client
        DispatchQueue.global(qos: .userInitiated).async {
            let r = Result { try work(client) }
            self.main {
                switch r {
                case .success:
                    self.notice = "\(label) \(ref)"
                    self.detail = nil; self.diff = nil; self.comments = nil
                    self.reload(quiet: true)
                    self.loadDetail()
                case .failure(let e):
                    self.errorMessage = Self.describe(e)
                }
                self.fire()
            }
        }
    }

    func pollNow() {
        let client = self.client
        DispatchQueue.global(qos: .userInitiated).async {
            let r = Result { try client.pollDaemon(configDirOverride: nil) }
            self.main {
                switch r {
                case .success:
                    self.notice = "Daemon poll requested"
                    DispatchQueue.main.asyncAfter(deadline: .now() + 2) { self.reload(quiet: true) }
                case .failure(let e):
                    self.errorMessage = Self.describe(e)
                }
                self.fire()
            }
        }
    }

    func openSelected() {
        guard let pr = selectedPR else { return }
        perform("Opened") { try $0.openPR(pr.ref) }
    }
}
