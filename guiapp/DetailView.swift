import AppKit

extension MainController {

    func clearStack(_ stack: NSStackView) {
        for v in stack.arrangedSubviews {
            stack.removeArrangedSubview(v)
            v.removeFromSuperview()
        }
    }

    func refreshDetail() {
        guard let pr = vm.selectedPR else {
            detailTitle.stringValue = "Select a PR"
            detailPill.stringValue = ""
            detailPill.isHidden = true
            detailSub.stringValue = "Choose a PR from the list to see detail."
            clearStack(overviewStack)
            overviewStack.addArrangedSubview(label("No PR selected.", size: 13, color: .secondaryLabelColor))
            diffText.string = ""
            clearStack(commentsStack)
            commentsHeader.stringValue = ""
            return
        }
        detailPill.isHidden = false
        detailTitle.stringValue = "#\(pr.number) \(vm.detail?.title ?? pr.title)"
        setPill(detailPill, status: pr.status)
        detailSub.stringValue = "\(pr.repo) · \(pr.feature)"
        for (i, v) in tabViews.enumerated() { v.isHidden = i != vm.detailTab.rawValue }
        tabSegment.selectedSegment = vm.detailTab.rawValue
        refreshDetailTabContent()
    }

    func refreshDetailTabContent() {
        switch vm.detailTab {
        case .overview: rebuildOverview()
        case .diff: refreshDiff()
        case .comments: refreshComments()
        }
    }

    // MARK: Overview

    func sectionStack(title: String) -> NSStackView {
        let t = label(title.uppercased(), size: 11, color: .secondaryLabelColor, bold: true)
        let s = NSStackView(views: [t])
        s.orientation = .vertical
        s.alignment = .leading
        s.spacing = 7
        s.edgeInsets = NSEdgeInsets(top: 10, left: 12, bottom: 12, right: 12)
        // Card surface so sections read as grouped panels, not a
        // loose label list. Detail root is controlBackground; cards
        // use textBackground with a hairline border.
        s.wantsLayer = true
        s.layer?.backgroundColor = NSColor.textBackgroundColor.cgColor
        s.layer?.cornerRadius = 10
        s.layer?.borderWidth = 1
        s.layer?.borderColor = NSColor.separatorColor.withAlphaComponent(0.55).cgColor
        s.translatesAutoresizingMaskIntoConstraints = false
        return s
    }

    func kvRow(_ key: String, _ value: String, color: NSColor = .labelColor) -> NSStackView {
        let k = label(key, size: 12, color: .secondaryLabelColor)
        k.widthAnchor.constraint(equalToConstant: 132).isActive = true
        k.setContentHuggingPriority(.required, for: .horizontal)
        let v = label(value, size: 13, color: color)
        v.isSelectable = true
        v.setContentHuggingPriority(.defaultLow, for: .horizontal)
        v.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        let r = NSStackView(views: [k, v])
        r.orientation = .horizontal
        r.alignment = .top
        r.spacing = 10
        r.translatesAutoresizingMaskIntoConstraints = false
        return r
    }

    func boolMark(_ b: Bool?) -> String { (b ?? false) ? "✓" : "✗" }

    /// Rebuilds replace all arranged content; NSScrollView then keeps
    /// an arbitrary offset (measured: PR card top clipped on load).
    /// Restore the pre-rebuild origin, clamped to the new document.
    /// Distance-from-top capture/restore. Bounds origin 0 anchors the
    /// document bottom in this scroll setup (measured: origin 0 with
    /// docH>clipH shows the last screenful), so preserving the raw
    /// origin across a rebuild that changes document height shows
    /// the wrong screenful. Pass 1 forces layout; pass 2 sticks.
    func restoreScrollOrigin(_ scroll: NSScrollView, fromTop: CGFloat) {
        func apply(_ scroll: NSScrollView) {
            scroll.layoutSubtreeIfNeeded()
            let docH = scroll.documentView?.frame.height ?? 0
            let maxY = max(0, docH - scroll.contentView.bounds.height)
            let y = max(0, maxY - fromTop)
            scroll.contentView.setBoundsOrigin(NSPoint(x: scroll.contentView.bounds.origin.x, y: y))
            scroll.reflectScrolledClipView(scroll.contentView)
        }
        DispatchQueue.main.async { [weak scroll] in
            guard let scroll else { return }
            apply(scroll)
            DispatchQueue.main.async { [weak scroll] in
                guard let scroll else { return }
                apply(scroll)
            }
        }
    }

    func rebuildOverview() {
        let capturedMaxY = max(0, (overviewScroll.documentView?.frame.height ?? 0) - overviewScroll.contentView.bounds.height)
        var fromTop = capturedMaxY - overviewScroll.contentView.bounds.origin.y
        let ref = vm.selectedPR?.ref
        if ref != overviewScrollRef { overviewScrollRef = ref; fromTop = 0 }
        clearStack(overviewStack)
        func add(_ v: NSView) {
            overviewStack.addArrangedSubview(v)
            v.widthAnchor.constraint(equalTo: overviewStack.widthAnchor).isActive = true
        }
        guard vm.selectedPR != nil else { return }
        guard let d = vm.detail else {
            if vm.detailLoading {
                add(hstack([spinView(), label("Loading detail…", size: 13, color: .secondaryLabelColor)], spacing: 8))
            } else {
                add(label("No detail loaded.", size: 13, color: .secondaryLabelColor))
            }
            restoreScrollOrigin(overviewScroll, fromTop: fromTop)
            return
        }

        // PR meta
        do {
            let s = sectionStack(title: "PR")
            s.addArrangedSubview(kvRow("Status", statusLabel(d.status)))
            s.addArrangedSubview(kvRow("Snapshot", d.snapshotPresent == true ? "available" : "none yet — never polled"))
            s.addArrangedSubview(kvRow("Stack", (d.stack ?? 0) > 0 ? "\(d.stack ?? 0)/\(d.stackTotal ?? 0)" : "—"))
            if let sn = d.snapshot {
                s.addArrangedSubview(kvRow("State", "\(sn.state ?? "—") · draft \(boolMark(sn.isDraft)) · \(sn.mergeable ?? "—")"))
                s.addArrangedSubview(kvRow("Diff size", "+\(sn.additions ?? 0) −\(sn.deletions ?? 0) (\(sn.changedFiles ?? 0) files)"))
                s.addArrangedSubview(kvRow("Branch", "\(sn.headRefName ?? "—") → \(sn.baseRefName ?? "—")"))
                s.addArrangedSubview(kvRow("Updated", "\(fmtDate(sn.updatedAt)) (\(ageString(sn.updatedAt)))"))
            }
            add(s)
        }

        if let v = d.derivation {
            let s = sectionStack(title: "Derivation")
            s.addArrangedSubview(kvRow("CI", "\(statusLabel(v.ciCategory ?? "—")) · require \(boolMark(v.requireCI))"))
            s.addArrangedSubview(kvRow("Review", "\(v.reviewDecision ?? "—") · approved \(boolMark(v.approved)) · ready \(boolMark(v.ready))"))
            s.addArrangedSubview(kvRow("Changes requested", "effective \(boolMark(v.effectiveChangesRequested)) · bypassed \(boolMark(v.changesRequestedBypassed))"))
            if let cr = v.crReviewers, !cr.isEmpty {
                s.addArrangedSubview(kvRow("CR reviewers", cr.joined(separator: ", ")))
            }
            s.addArrangedSubview(kvRow("Conflicting", boolMark(v.conflicting)))
            var blockedTxt = boolMark(v.stackBlocked)
            if let bp = v.blockingPRs, !bp.isEmpty {
                blockedTxt += " by " + bp.map { "#\($0)" }.joined(separator: ", ")
            }
            s.addArrangedSubview(kvRow("Stack blocked", blockedTxt))
            if let fc = v.failingChecks, !fc.isEmpty {
                s.addArrangedSubview(kvRow("Failing checks", fc.joined(separator: ", "), color: .systemRed))
            }
            add(s)
        }

        if let sn = d.snapshot {
            if let checks = sn.checks, !checks.isEmpty {
                let s = sectionStack(title: "Checks (\(checks.count))")
                for c in checks {
                    let g = ciGlyph(c.category)
                    let icon = label(g.0, size: 13, color: g.1, bold: true)
                    icon.widthAnchor.constraint(equalToConstant: 18).isActive = true
                    let name = label(c.name ?? "check", size: 13)
                    name.isSelectable = true
                    let concl = label(c.conclusion ?? c.status ?? "", size: 11, color: .secondaryLabelColor)
                    s.addArrangedSubview(hstack([icon, name, concl], spacing: 6))
                }
                add(s)
            }
            if let revs = sn.latestReviews, !revs.isEmpty {
                let s = sectionStack(title: "Latest reviews")
                for r in revs {
                    let col: NSColor = r.state == "APPROVED" ? .systemGreen : (r.state == "CHANGES_REQUESTED" ? .systemRed : .secondaryLabelColor)
                    let line = "\(r.authorLogin ?? "(deleted user)")  \(r.state ?? "")  \(fmtDate(r.submittedAt))" + (r.changesRequested == true ? "  [changes requested]" : "")
                    let l = label(line, size: 13, color: col)
                    l.isSelectable = true
                    s.addArrangedSubview(l)
                }
                add(s)
            }
            if let reqs = sn.reviewRequests, !reqs.isEmpty {
                let s = sectionStack(title: "Review requests")
                let l = label(reqs.map(\.label).joined(separator: ", "), size: 13)
                l.isSelectable = true
                s.addArrangedSubview(l)
                add(s)
            }
            let s = sectionStack(title: "Snapshot")
            s.addArrangedSubview(kvRow("Unresolved threads", "\(sn.unresolvedCount ?? 0)"))
            add(s)
        }

        do {
            let s = sectionStack(title: "Flags")
            var any = false
            if let t = d.selfReviewedAt { s.addArrangedSubview(kvRow("Self-reviewed", "\(fmtDate(t)) (\(ageString(t)))")); any = true }
            if let t = d.teamAskedAt { s.addArrangedSubview(kvRow("Team asked", "\(fmtDate(t)) (\(ageString(t)))")); any = true }
            if let t = d.snoozedUntil { s.addArrangedSubview(kvRow("Snoozed until", fmtDate(t))); any = true }
            if d.snoozed == true { s.addArrangedSubview(kvRow("Snoozed", "yes")); any = true }
            if let t = d.waitingSince { s.addArrangedSubview(kvRow("Waiting since", "\(fmtDate(t)) (\(ageString(t)))")); any = true }
            if !any { s.addArrangedSubview(label("None set", size: 13, color: .secondaryLabelColor)) }
            add(s)
        }

        if let n = d.stackNeighbors, n.lower != nil || n.higher != nil {
            let s = sectionStack(title: "Stack neighbours")
            if let lo = n.lower {
                s.addArrangedSubview(kvRow("Lower", "#\(lo.number ?? 0) \(lo.title ?? "") — stack \(lo.stack ?? 0) [\(statusLabel(lo.status ?? ""))]"))
            }
            if let hi = n.higher {
                s.addArrangedSubview(kvRow("Higher", "#\(hi.number ?? 0) \(hi.title ?? "") — stack \(hi.stack ?? 0) [\(statusLabel(hi.status ?? ""))]"))
            }
            add(s)
        }
        restoreScrollOrigin(overviewScroll, fromTop: fromTop)
    }

    func spinView() -> NSProgressIndicator {
        let p = NSProgressIndicator()
        p.style = .spinning
        p.controlSize = .small
        p.startAnimation(nil)
        p.translatesAutoresizingMaskIntoConstraints = false
        return p
    }

    // MARK: Diff

    func refreshDiff() {
        // Wide/tall document frame: viewport anchors to bottom after
        // text replacement (same semantics as Overview scroll).
        // Capture distance-from-top, restore after layout at x=0.
        let capturedMaxY = max(0, diffText.frame.height - diffScroll.contentView.bounds.height)
        let fromTop = capturedMaxY - diffScroll.contentView.bounds.origin.y
        func scheduleRestore() {
            DispatchQueue.main.async { [weak self] in
                guard let self else { return }
                self.diffScroll.layoutSubtreeIfNeeded()
                let maxY = max(0, self.diffText.frame.height - self.diffScroll.contentView.bounds.height)
                let y = max(0, maxY - fromTop)
                self.diffScroll.contentView.setBoundsOrigin(NSPoint(x: 0, y: y))
                self.diffScroll.reflectScrolledClipView(self.diffScroll.contentView)
            }
        }
        guard let d = vm.diff else {
            if vm.selectedPR != nil {
                diffText.string = "Loading diff… (runs gh pr diff)\n"
                scheduleRestore()
            }
            return
        }
        let patch = d.patch ?? ""
        let attr = NSMutableAttributedString()
        let mono = NSFont.monospacedSystemFont(ofSize: 12, weight: .regular)
        let monoBold = NSFont.monospacedSystemFont(ofSize: 12, weight: .semibold)
        if let adds = d.additions, let dels = d.deletions {
            let files = d.files.map { " · \($0) file\($0 == 1 ? "" : "s")" } ?? ""
            let head = NSAttributedString(
                string: "+\(adds) −\(dels)\(files)\n\n",
                attributes: [.font: monoBold, .foregroundColor: NSColor.secondaryLabelColor])
            attr.append(head)
        }
        if patch.isEmpty {
            attr.append(NSAttributedString(string: "No diff (empty patch).", attributes: [.font: mono, .foregroundColor: NSColor.secondaryLabelColor]))
            diffText.textStorage?.setAttributedString(attr)
            scheduleRestore()
            return
        }
        for line in patch.components(separatedBy: "\n") {
            var attrs: [NSAttributedString.Key: Any] = [.font: mono]
            if line.hasPrefix("@@") {
                attrs[.font] = monoBold
                attrs[.foregroundColor] = NSColor.systemBlue
                attrs[.backgroundColor] = NSColor.systemBlue.withAlphaComponent(0.10)
            } else if line.hasPrefix("+++") || line.hasPrefix("---") {
                attrs[.font] = monoBold
                attrs[.foregroundColor] = NSColor.labelColor
            } else if line.hasPrefix("+") {
                attrs[.foregroundColor] = NSColor.systemGreen
                attrs[.backgroundColor] = NSColor.systemGreen.withAlphaComponent(0.12)
            } else if line.hasPrefix("-") {
                attrs[.foregroundColor] = NSColor.systemRed
                attrs[.backgroundColor] = NSColor.systemRed.withAlphaComponent(0.12)
            } else if line.hasPrefix("diff --git") || line.hasPrefix("index ") {
                attrs[.foregroundColor] = NSColor.secondaryLabelColor
            } else {
                attrs[.foregroundColor] = NSColor.labelColor.withAlphaComponent(0.85)
            }
            attr.append(NSAttributedString(string: line + "\n", attributes: attrs))
        }
        diffText.textStorage?.setAttributedString(attr)
        scheduleRestore()
    }

    // MARK: Comments

    func refreshComments() {
        let capturedMaxY = max(0, (commentsScroll.documentView?.frame.height ?? 0) - commentsScroll.contentView.bounds.height)
        var fromTop = capturedMaxY - commentsScroll.contentView.bounds.origin.y
        let ref = vm.selectedPR?.ref
        if ref != commentsScrollRef { commentsScrollRef = ref; fromTop = 0 }
        clearStack(commentsStack)
        guard let pr = vm.selectedPR else { return }
        _ = pr
        guard let c = vm.comments, let items = c.items else {
            commentsHeader.stringValue = "Loading comments… (live gh)"
            commentsStack.addArrangedSubview(label("Loading…", size: 13, color: .secondaryLabelColor))
            restoreScrollOrigin(commentsScroll, fromTop: fromTop)
            return
        }
        commentsHeader.stringValue = "\(items.count) items · \(c.unresolvedThreads ?? 0) unresolved threads"
        if items.isEmpty {
            commentsStack.addArrangedSubview(label("No comments yet.", size: 13, color: .secondaryLabelColor))
            restoreScrollOrigin(commentsScroll, fromTop: fromTop)
            return
        }
        for item in items {
            let card = commentCard(item)
            commentsStack.addArrangedSubview(card)
            card.widthAnchor.constraint(equalTo: commentsStack.widthAnchor, constant: -16).isActive = true
        }
        restoreScrollOrigin(commentsScroll, fromTop: fromTop)
    }

    func commentCard(_ item: CommentItem) -> NSView {
        let dimmed = item.kind == "thread" && item.resolvedThread
        let card = NSBox()
        card.boxType = .custom
        card.borderWidth = 1
        card.borderColor = NSColor.separatorColor.withAlphaComponent(0.65)
        card.fillColor = NSColor.textBackgroundColor
        card.cornerRadius = 10
        card.titlePosition = .noTitle

        let author = label(item.author ?? "?", size: 13, bold: true)
        author.setContentHuggingPriority(.required, for: .horizontal)
        var metaParts: [String] = []
        if let k = item.kind { metaParts.append(k) }
        if let st = item.state { metaParts.append(st) }
        if dimmed { metaParts.append("resolved") }
        if let p = item.path { metaParts.append(p) }
        let meta = label(metaParts.joined(separator: " · "), size: 11, color: .secondaryLabelColor)
        meta.maximumNumberOfLines = 1
        meta.lineBreakMode = .byTruncatingTail
        meta.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        let age = label(ageString(item.createdAt), size: 11, color: .secondaryLabelColor)
        age.setContentHuggingPriority(.required, for: .horizontal)
        let header = hstack([author, meta, NSView(), age], spacing: 6)
        (header.arrangedSubviews[2] as NSView).widthAnchor.constraint(greaterThanOrEqualToConstant: 8).isActive = true

        let stack = NSStackView()
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 8
        stack.edgeInsets = NSEdgeInsets(top: 10, left: 12, bottom: 12, right: 12)
        stack.translatesAutoresizingMaskIntoConstraints = false
        stack.addArrangedSubview(header)
        header.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -20).isActive = true

        if let body = item.body, !body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            let b = label(body, size: 13)
            b.isSelectable = true
            b.alphaValue = dimmed ? 0.55 : 1.0
            stack.addArrangedSubview(b)
            b.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -20).isActive = true
        }

        if let replies = item.replies, !replies.isEmpty {
            let rs = NSStackView()
            rs.orientation = .vertical
            rs.alignment = .leading
            rs.spacing = 8
            rs.edgeInsets = NSEdgeInsets(top: 8, left: 10, bottom: 8, right: 10)
            rs.wantsLayer = true
            rs.layer?.backgroundColor = NSColor.controlBackgroundColor.withAlphaComponent(0.45).cgColor
            rs.layer?.cornerRadius = 8
            rs.layer?.masksToBounds = true
            rs.translatesAutoresizingMaskIntoConstraints = false
            for r in replies {
                let rl = NSStackView()
                rl.orientation = .vertical
                rl.alignment = .leading
                rl.spacing = 2
                rl.translatesAutoresizingMaskIntoConstraints = false
                rl.addArrangedSubview(hstack([
                    label(r.author ?? "?", size: 12, bold: true),
                    label(ageString(r.createdAt), size: 11, color: .secondaryLabelColor),
                ], spacing: 6))
                if let b = r.body, !b.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    let bl = label(b, size: 13)
                    bl.isSelectable = true
                    bl.alphaValue = dimmed ? 0.55 : 1.0
                    rl.addArrangedSubview(bl)
                }
                rs.addArrangedSubview(rl)
                rl.widthAnchor.constraint(equalTo: rs.widthAnchor).isActive = true
            }
            stack.addArrangedSubview(rs)
            rs.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -36).isActive = true
        }

        if item.kind == "thread", let tid = item.threadId {
            if replyThreadId == tid {
                let tv = NSTextView()
                tv.identifier = NSUserInterfaceItemIdentifier("reply777")
                tv.isRichText = false
                tv.font = .systemFont(ofSize: 13)
                tv.frame = NSRect(x: 0, y: 0, width: 400, height: 58)
                tv.drawsBackground = true
                tv.backgroundColor = NSColor.textBackgroundColor
                tv.textContainerInset = NSSize(width: 8, height: 6)
                tv.wantsLayer = true
                tv.layer?.cornerRadius = 6
                tv.layer?.borderWidth = 1
                tv.layer?.borderColor = NSColor.separatorColor.withAlphaComponent(0.6).cgColor
                tv.heightAnchor.constraint(equalToConstant: 58).isActive = true
                tv.translatesAutoresizingMaskIntoConstraints = false
                let replyBtn = NSButton(title: "Reply", target: self, action: #selector(replyClicked))
                replyBtn.bezelStyle = .rounded
                let cancelBtn = NSButton(title: "Cancel", target: self, action: #selector(replyCancelClicked))
                cancelBtn.bezelStyle = .rounded
                let row = hstack([tv, replyBtn, cancelBtn], spacing: 6)
                row.alignment = .top
                stack.addArrangedSubview(row)
                row.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -20).isActive = true
                tv.widthAnchor.constraint(greaterThanOrEqualToConstant: 240).isActive = true
            } else {
                let btn = NSButton(title: "Reply in thread", target: self, action: #selector(replyToggleClicked))
                btn.bezelStyle = .rounded
                btn.controlSize = .small
                btn.identifier = NSUserInterfaceItemIdentifier(tid)
                stack.addArrangedSubview(btn)
            }
        }

        card.addSubview(stack)
        stack.pinToSuperview()
        card.translatesAutoresizingMaskIntoConstraints = false
        return card
    }

    @objc func replyCancelClicked() {
        replyThreadId = nil
        refreshComments()
    }
}
