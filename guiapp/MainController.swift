import AppKit

final class MainController: NSObject, NSTableViewDataSource, NSTableViewDelegate, NSWindowDelegate, NSSplitViewDelegate {
    let vm = ViewModel()
    var window: NSWindow!

    var bannerLabel: NSTextField!
    var bannerBox: NSBox!
    var sidebarTable: NSTableView!
    var sidebarColumn: NSTableColumn!
    var prTable: NSTableView!
    var searchField: NSSearchField!
    var footerLabel: NSTextField!
    var daemonLabel: NSTextField!
    var programmatic = false

    // Detail pane views
    var detailTitle: NSTextField!
    var detailPill: NSTextField!
    var detailSub: NSTextField!
    var tabSegment: NSSegmentedControl!
    var overviewStack: NSStackView!
    var diffText: NSTextView!
    var commentsStack: NSStackView!
    var commentsHeader: NSTextField!
    var commentComposer: NSTextView!
    var detailScrolls: [NSView] = [] // not used; placeholder
    var overviewScroll: NSScrollView!
    var diffScroll: NSScrollView!
    var commentsScroll: NSScrollView!
    var tabViews: [NSView] = []

    var bannerHeight: NSLayoutConstraint!
    var splitView: NSSplitView!
    var detailRoot: NSView!
    var detailToggleButton: NSButton!
    var detailCloseButton: NSButton!
    // Detail pane visibility + remembered width. Titles/body text wrap
    // badly below ~560pt, so the pane has a fixed minimum width when
    // open; sidebar/list minimums size the window minimum together.
    var detailVisible = true
    var detailWidth: CGFloat = 600
    let detailMinWidth: CGFloat = 560
    let detailMaxWidth: CGFloat = 720
    let sidebarMinWidth: CGFloat = 180
    let sidebarMaxWidth: CGFloat = 300
    let listMinWidth: CGFloat = 320
    var prMenuActionItems: [NSMenuItem] = []
    var overviewScrollRef: String?
    var commentsScrollRef: String?
    var replyThreadId: String?
    var approveSheet: NSWindow?
    var approveText: NSTextView!
    var lastErrorShown: String?
    var lastNoticeShown: String?

    // MARK: - Window build

    func buildWindow() {
        window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 1280, height: 760),
            styleMask: [.titled, .closable, .resizable, .miniaturizable],
            backing: .buffered, defer: false)
        window.title = "pr-manager"
        // Minimum fits sidebar + list + detail at their fixed minimums.
        window.minSize = NSSize(width: 1080, height: 640)
        window.center()
        buildMenu()

        guard let content = window.contentView else { return }

        // Banner (height driven by bannerHeight constraint; 0 = collapsed)
        bannerBox = NSBox()
        bannerBox.boxType = .custom
        bannerBox.borderWidth = 0
        bannerBox.fillColor = NSColor.systemOrange.withAlphaComponent(0.18)
        bannerLabel = label("", size: 13)
        bannerLabel.lineBreakMode = .byWordWrapping
        bannerBox.addSubview(bannerLabel)
        bannerLabel.pinToSuperview(insets: NSEdgeInsets(top: 5, left: 10, bottom: 5, right: 10))
        bannerBox.translatesAutoresizingMaskIntoConstraints = false
        content.addSubview(bannerBox)
        bannerHeight = bannerBox.heightAnchor.constraint(equalToConstant: 0)
        bannerHeight.isActive = true

        // Footer
        let footer = NSStackView()
        footer.orientation = .horizontal
        footer.spacing = 10
        footer.edgeInsets = NSEdgeInsets(top: 4, left: 10, bottom: 4, right: 10)
        footer.translatesAutoresizingMaskIntoConstraints = false
        footerLabel = label("", size: 11, color: .secondaryLabelColor)
        daemonLabel = label("", size: 11, color: .secondaryLabelColor)
        let spacer = NSView()
        spacer.translatesAutoresizingMaskIntoConstraints = false
        footer.addArrangedSubview(spacer)
        footer.addArrangedSubview(footerLabel)
        footer.addArrangedSubview(daemonLabel)
        content.addSubview(footer)

        // Split view: sidebar | list | detail. Panes use autoresizing
        // masks (split view manages frames); children pin inside panes.
        splitView = NSSplitView()
        splitView.isVertical = true // true = side-by-side panes, vertical dividers
        splitView.dividerStyle = .thin
        splitView.delegate = self
        splitView.translatesAutoresizingMaskIntoConstraints = false
        content.addSubview(splitView)
        splitView.addSubview(buildSidebar())
        splitView.addSubview(buildList())
        // One detail pane, docked as the third split pane. Overview,
        // Diff and Comments are tabs inside this single pane (see
        // buildDetail / showDetailTab); there is no second detail
        // window with duplicated header/tab chrome.
        detailRoot = buildDetail()
        splitView.addSubview(detailRoot)

        NSLayoutConstraint.activate([
            bannerBox.topAnchor.constraint(equalTo: content.topAnchor),
            bannerBox.leadingAnchor.constraint(equalTo: content.leadingAnchor),
            bannerBox.trailingAnchor.constraint(equalTo: content.trailingAnchor),
            splitView.topAnchor.constraint(equalTo: bannerBox.bottomAnchor),
            splitView.leadingAnchor.constraint(equalTo: content.leadingAnchor),
            splitView.trailingAnchor.constraint(equalTo: content.trailingAnchor),
            splitView.bottomAnchor.constraint(equalTo: footer.topAnchor),
            footer.leadingAnchor.constraint(equalTo: content.leadingAnchor),
            footer.trailingAnchor.constraint(equalTo: content.trailingAnchor),
            footer.bottomAnchor.constraint(equalTo: content.bottomAnchor),
            footer.heightAnchor.constraint(equalToConstant: 26),
        ])

        vm.onChange = { [weak self] in self?.refreshUI() }
        window.makeKeyAndOrderFront(nil)
        app.activate(ignoringOtherApps: true)
        DispatchQueue.main.async { [weak self] in
            guard let self, let sv = self.splitView else { return }
            sv.layoutSubtreeIfNeeded()
            let w = sv.bounds.width
            sv.setPosition(232, ofDividerAt: 0)
            if self.detailVisible {
                sv.setPosition(max(512, w - self.detailWidth), ofDividerAt: 1)
            }
            sv.setHoldingPriority(.defaultHigh, forSubviewAt: 1)
            sv.setHoldingPriority(.defaultHigh, forSubviewAt: 2)
        }
    }

    // MARK: - Split view sizing (sidebar | list | detail)

    func splitView(_ splitView: NSSplitView, constrainMinCoordinate proposedMinimumPosition: Int, ofSubviewAt dividerIndex: Int) -> Int {
        if dividerIndex == 0 { return Int(sidebarMinWidth) }
        // divider 1: sidebar min + list min. Hidden detail: pin at edge.
        return detailVisible ? Int(sidebarMinWidth + listMinWidth) : Int(splitView.bounds.width)
    }

    func splitView(_ splitView: NSSplitView, constrainMaxCoordinate proposedMaximumPosition: Int, ofSubviewAt dividerIndex: Int) -> Int {
        if dividerIndex == 0 { return Int(sidebarMaxWidth) }
        // divider 1 max keeps the detail pane at its fixed minimum.
        return detailVisible ? Int(splitView.bounds.width) - Int(detailMinWidth) : Int(splitView.bounds.width)
    }

    /// Own pane sizing. Default NSSplitView adjustment redistributes
    /// by pane fitting sizes (list column fitting ~750pt squeezed the
    /// detail pane to a sliver, splitter stuck at 982). Sidebar keeps
    /// its width (clamped), detail keeps its width (fixed minimum,
    /// remembered when closed), list pane absorbs window resizes.
    /// Dragged borders persist via current frame widths.
    func splitView(_ splitView: NSSplitView, resizeSubviewsWithOldSize oldSize: NSSize) {
        guard splitView.subviews.count == 3 else { return }
        let w = splitView.bounds.width
        let h = splitView.bounds.height
        let div = splitView.dividerThickness
        var sidebarW = splitView.subviews[0].frame.width
        if sidebarW <= 0 { sidebarW = 232 }
        sidebarW = min(max(sidebarW, sidebarMinWidth), sidebarMaxWidth)
        var detailW: CGFloat = 0
        if detailVisible {
            var desired = splitView.subviews[2].frame.width
            if desired <= 0 { desired = detailWidth }
            detailW = min(max(desired, detailMinWidth), detailMaxWidth)
        }
        var listW = w - sidebarW - detailW - 2 * div
        if listW < listMinWidth {
            listW = listMinWidth
            var overflow = sidebarW + detailW + listW + 2 * div - w
            if overflow > 0 {
                let cut = min(overflow, sidebarW - sidebarMinWidth)
                sidebarW -= cut
                overflow -= cut
            }
            if overflow > 0 && detailVisible {
                detailW = max(0, detailW - overflow)
                overflow = 0
            }
            listW = max(0, w - sidebarW - detailW - 2 * div)
        }
        splitView.subviews[0].frame = NSRect(x: 0, y: 0, width: sidebarW, height: h)
        splitView.subviews[1].frame = NSRect(x: sidebarW + div, y: 0, width: listW, height: h)
        splitView.subviews[2].frame = NSRect(x: sidebarW + listW + 2 * div, y: 0, width: detailW, height: h)
        // Keep the sidebar column matched to pane width minus the
        // wrap insets (8+8); otherwise the fixed 232pt column
        // overflows and cell text clips mid-word at narrow widths.
        if let col = sidebarColumn {
            let target = max(120, sidebarW - 16)
            if abs(col.width - target) > 0.5 { col.width = target }
        }
        if detailVisible && detailW >= detailMinWidth { detailWidth = detailW }
    }

    /// Show/hide the detail pane. Closing remembers the open width;
    /// list pane absorbs the space. Reopen via toggle button, menu,
    /// tab shortcut, or by clicking a PR in the list.
    func setDetailVisible(_ visible: Bool) {
        guard splitView != nil else { detailVisible = visible; return }
        if !visible, let root = detailRoot, root.frame.width >= detailMinWidth {
            detailWidth = min(max(root.frame.width, detailMinWidth), detailMaxWidth)
        }
        detailVisible = visible
        detailToggleButton?.toolTip = visible ? "Hide detail pane" : "Show detail pane"
        // adjustSubviews alone did not re-run sizing with unchanged
        // bounds (close click measured as noop); drive divider and
        // delegate resize explicitly.
        if visible {
            splitView.setPosition(splitView.bounds.width - detailWidth, ofDividerAt: 1)
        } else {
            splitView.setPosition(splitView.bounds.width, ofDividerAt: 1)
        }
        splitView.adjustSubviews()
        splitView(splitView, resizeSubviewsWithOldSize: splitView.bounds.size)
        splitView.layoutSubtreeIfNeeded()
    }

    func openDetailPane() {
        if !detailVisible { setDetailVisible(true) }
    }

    @objc func toggleDetailClicked() { setDetailVisible(!detailVisible) }
    @objc func closeDetailClicked() { setDetailVisible(false) }

    func separator() -> NSBox {
        let b = NSBox()
        b.boxType = .separator
        return b
    }

    func buildSidebar() -> NSView {
        let wrap = NSView()
        wrap.wantsLayer = true
        wrap.layer?.backgroundColor = NSColor.controlBackgroundColor.cgColor
        let header = label("Features", size: 11, color: .secondaryLabelColor, bold: true)
        sidebarTable = NSTableView()
        sidebarTable.headerView = nil
        sidebarTable.rowHeight = 40
        sidebarTable.dataSource = self
        sidebarTable.delegate = self
        sidebarTable.intercellSpacing = NSSize(width: 0, height: 2)
        let col = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("sidebar"))
        col.width = 232
        col.minWidth = 160
        col.resizingMask = [.autoresizingMask]
        sidebarColumn = col
        sidebarTable.addTableColumn(col)
        let scroll = scrollView(with: sidebarTable)
        wrap.addSubview(header)
        wrap.addSubview(scroll)
        header.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            header.topAnchor.constraint(equalTo: wrap.topAnchor, constant: 8),
            header.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 8),
            scroll.topAnchor.constraint(equalTo: header.bottomAnchor, constant: 4),
            scroll.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 8),
            scroll.trailingAnchor.constraint(equalTo: wrap.trailingAnchor, constant: -8),
            scroll.bottomAnchor.constraint(equalTo: wrap.bottomAnchor, constant: -8),
        ])
        return wrap
    }

    func buildList() -> NSView {
        let wrap = NSView()
        searchField = NSSearchField()
        searchField.placeholderString = "Search title, repo, #number, status…"
        searchField.target = self
        searchField.action = #selector(searchChanged)
        searchField.translatesAutoresizingMaskIntoConstraints = false

        let refresh = NSButton(image: NSImage(systemSymbolName: "arrow.clockwise", accessibilityDescription: "Refresh")!, target: self, action: #selector(refreshClicked))
        refresh.bezelStyle = .rounded
        refresh.toolTip = "Refresh (⌘R)"
        detailToggleButton = NSButton(image: NSImage(systemSymbolName: "sidebar.right", accessibilityDescription: "Toggle detail pane")!, target: self, action: #selector(toggleDetailClicked))
        detailToggleButton.bezelStyle = .rounded
        detailToggleButton.toolTip = "Hide detail pane"
        let srow = NSStackView(views: [searchField, refresh, detailToggleButton])
        srow.orientation = .horizontal
        srow.spacing = 6
        searchField.widthAnchor.constraint(greaterThanOrEqualToConstant: 200).isActive = true

        let pt = PRTableView()
        pt.menuHandler = self
        prTable = pt
        prTable.headerView = nil
        prTable.rowHeight = 64
        prTable.dataSource = self
        prTable.delegate = self
        prTable.target = self
        prTable.doubleAction = #selector(prDoubleClicked)
        let col = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("pr"))
        col.width = 392
        col.minWidth = 220
        col.resizingMask = [.autoresizingMask]
        prTable.addTableColumn(col)
        let scroll = scrollView(with: prTable)
        wrap.addSubview(srow)
        wrap.addSubview(scroll)
        srow.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            srow.topAnchor.constraint(equalTo: wrap.topAnchor, constant: 8),
            srow.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 8),
            srow.trailingAnchor.constraint(equalTo: wrap.trailingAnchor, constant: -8),
            scroll.topAnchor.constraint(equalTo: srow.bottomAnchor, constant: 6),
            scroll.leadingAnchor.constraint(equalTo: wrap.leadingAnchor, constant: 8),
            scroll.trailingAnchor.constraint(equalTo: wrap.trailingAnchor, constant: -8),
            scroll.bottomAnchor.constraint(equalTo: wrap.bottomAnchor, constant: -8),
        ])
        return wrap
    }

    func buildDetail() -> NSView {
        let root = NSView()
        root.wantsLayer = true
        root.layer?.backgroundColor = NSColor.controlBackgroundColor.cgColor

        detailCloseButton = NSButton(image: NSImage(systemSymbolName: "xmark", accessibilityDescription: "Close detail pane")!, target: self, action: #selector(closeDetailClicked))
        detailCloseButton.bezelStyle = .circular
        detailCloseButton.controlSize = .small
        detailCloseButton.toolTip = "Close detail pane (click a PR or the sidebar button to reopen)"
        detailCloseButton.translatesAutoresizingMaskIntoConstraints = false
        root.addSubview(detailCloseButton)

        detailTitle = label("", size: 16, bold: true)
        detailTitle.font = .systemFont(ofSize: 17, weight: .semibold)
        // Bound the wrapping label: unbounded height at fitting width
        // was the old detail-window collapse (see git history in code
        // comments at the removed sheet layout).
        detailTitle.maximumNumberOfLines = 2
        // Required vertical hugging: a wrapping label in the
        // top-to-bottom header chain otherwise absorbs all leftover
        // height (measured 618pt tall), pushing pillRow, actions,
        // tabs and tab container off-layout. The tab container must
        // absorb leftover height instead.
        detailTitle.setContentHuggingPriority(.required, for: .vertical)
        detailTitle.setContentCompressionResistancePriority(.required, for: .vertical)
        root.addSubview(detailTitle)

        detailPill = pillField("")
        detailSub = label("", size: 12, color: .secondaryLabelColor)
        detailSub.maximumNumberOfLines = 1
        detailSub.lineBreakMode = .byTruncatingTail
        let pillRow = NSStackView(views: [detailPill, detailSub])
        pillRow.orientation = .horizontal
        pillRow.spacing = 8
        pillRow.translatesAutoresizingMaskIntoConstraints = false
        root.addSubview(pillRow)

        // Actions row
        let openBtn = actionButton("Open", #selector(openClicked)); openBtn.target = self
        let approveBtn = actionButton("Approve…", #selector(approveClicked)); approveBtn.target = self
        let rereqBtn = actionButton("Re-request", #selector(rerequestClicked)); rereqBtn.target = self
        let markBtn = popupButton(title: "Mark", items: ["Self-reviewed", "Team asked", "—", "Unset self-reviewed"], tagPrefix: 100)
        markBtn.target = self
        markBtn.action = #selector(markSelected)
        // Popup width hint: intrinsic width follows the longest menu
        // item, which pushed Merge off the pane at ~560pt detail width.
        // Low priority so the row can compress at narrow pane widths.
        let markW = markBtn.widthAnchor.constraint(equalToConstant: 88)
        markW.priority = .defaultLow
        markW.isActive = true
        let snoozeBtn = popupButton(title: "Snooze", items: ["30m", "24h", "2d", "1w", "—", "Unsnooze"], tagPrefix: 200)
        snoozeBtn.target = self
        snoozeBtn.action = #selector(snoozeSelected)
        let snoozeW = snoozeBtn.widthAnchor.constraint(equalToConstant: 88)
        snoozeW.priority = .defaultLow
        snoozeW.isActive = true
        let mergeBtn = actionButton("Merge…", #selector(mergeClicked)); mergeBtn.target = self
        mergeBtn.bezelColor = NSColor.systemRed.withAlphaComponent(0.22)
        mergeBtn.font = .systemFont(ofSize: 13, weight: .semibold)
        // Let the row compress (truncate titles) instead of clipping
        // buttons off-pane when the detail pane is at minimum width.
        for b in [openBtn, approveBtn, rereqBtn, markBtn, snoozeBtn, mergeBtn] {
            b.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
            b.setContentHuggingPriority(.defaultLow, for: .horizontal)
        }
        let arow = NSStackView(views: [openBtn, approveBtn, rereqBtn, NSView(), mergeBtn])
        arow.orientation = .horizontal
        arow.spacing = 6
        arow.translatesAutoresizingMaskIntoConstraints = false
        root.addSubview(arow)
        // Second actions row: Mark/Snooze popups. One row of six
        // controls needs ~520pt and clipped at minimum pane widths;
        // two rows fit at every width the split delegate allows.
        let arow2 = NSStackView(views: [markBtn, snoozeBtn, NSView()])
        arow2.orientation = .horizontal
        arow2.spacing = 6
        arow2.translatesAutoresizingMaskIntoConstraints = false
        root.addSubview(arow2)

        tabSegment = NSSegmentedControl(labels: ["Overview", "Diff", "Comments"], trackingMode: .selectOne, target: self, action: #selector(tabChanged))
        tabSegment.selectedSegment = 0
        tabSegment.segmentStyle = .automatic
        tabSegment.segmentDistribution = .fillEqually
        tabSegment.setContentHuggingPriority(.required, for: .vertical)
        tabSegment.setContentCompressionResistancePriority(.required, for: .vertical)
        tabSegment.translatesAutoresizingMaskIntoConstraints = false
        root.addSubview(tabSegment)

        // Overview tab
        overviewStack = NSStackView()
        overviewStack.orientation = .vertical
        overviewStack.alignment = .leading
        overviewStack.spacing = 12
        overviewStack.edgeInsets = NSEdgeInsets(top: 2, left: 0, bottom: 16, right: 0)
        overviewStack.translatesAutoresizingMaskIntoConstraints = false
        let ovDoc = NSView()
        ovDoc.translatesAutoresizingMaskIntoConstraints = false
        ovDoc.addSubview(overviewStack)
        overviewStack.pinToSuperview()
        overviewScroll = scrollView(with: ovDoc)
        ovDoc.widthAnchor.constraint(equalTo: overviewScroll.contentView.widthAnchor).isActive = true

        // Diff tab. No line wrap: long lines scroll horizontally
        // instead of wrapping mid-token (wrap at pane width mangled
        // code). Wide fixed document frame + infinite container width.
        diffText = NSTextView()
        diffText.isRichText = true
        diffText.isEditable = false
        diffText.font = NSFont.monospacedSystemFont(ofSize: 12, weight: .regular)
        diffText.textContainerInset = NSSize(width: 10, height: 10)
        diffText.backgroundColor = NSColor.textBackgroundColor
        diffText.drawsBackground = true
        diffText.isVerticallyResizable = true
        // Proven rendering setup (measured): horizontally resizable +
        // infinite container width stops mid-token wrapping; long
        // lines clip at pane edge. isHorizontallyResizable=false
        // blanked the text entirely, so keep this.
        diffText.isHorizontallyResizable = true
        diffText.textContainer?.widthTracksTextView = false
        diffText.textContainer?.containerSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        diffText.minSize = NSSize(width: 0, height: 0)
        diffText.maxSize = NSSize(width: CGFloat.greatestFiniteMagnitude, height: CGFloat.greatestFiniteMagnitude)
        diffText.frame = NSRect(x: 0, y: 0, width: 4000, height: 800)
        diffText.autoresizingMask = []
        diffScroll = scrollView(with: diffText)
        diffScroll.hasHorizontalScroller = true
        diffScroll.autohidesScrollers = false

        // Comments tab
        commentsHeader = label("", size: 12, color: .secondaryLabelColor, bold: true)
        commentsStack = NSStackView()
        commentsStack.orientation = .vertical
        commentsStack.alignment = .leading
        commentsStack.spacing = 10
        commentsStack.edgeInsets = NSEdgeInsets(top: 8, left: 8, bottom: 8, right: 8)
        commentsStack.translatesAutoresizingMaskIntoConstraints = false
        let cDoc = NSView()
        cDoc.translatesAutoresizingMaskIntoConstraints = false
        cDoc.addSubview(commentsStack)
        commentsStack.pinToSuperview()
        commentsStack.widthAnchor.constraint(equalTo: cDoc.widthAnchor).isActive = true
        commentsScroll = scrollView(with: cDoc)
        cDoc.widthAnchor.constraint(equalTo: commentsScroll.contentView.widthAnchor).isActive = true
        commentComposer = NSTextView()
        commentComposer.isRichText = false
        commentComposer.font = .systemFont(ofSize: 13)
        commentComposer.frame = NSRect(x: 0, y: 0, width: 300, height: 58)
        commentComposer.drawsBackground = true
        commentComposer.backgroundColor = NSColor.textBackgroundColor
        commentComposer.textContainerInset = NSSize(width: 8, height: 6)
        commentComposer.wantsLayer = true
        commentComposer.layer?.cornerRadius = 6
        commentComposer.layer?.borderWidth = 1
        commentComposer.layer?.borderColor = NSColor.separatorColor.withAlphaComponent(0.6).cgColor
        let commentBtn = actionButton("Comment", #selector(postCommentClicked)); commentBtn.target = self
        let composerRow = NSStackView(views: [commentComposer, commentBtn])
        composerRow.orientation = .horizontal
        composerRow.alignment = .bottom
        composerRow.spacing = 6
        commentComposer.heightAnchor.constraint(equalToConstant: 58).isActive = true

        let commentsRoot = NSView()
        commentsRoot.addSubview(commentsHeader)
        commentsRoot.addSubview(commentsScroll)
        commentsRoot.addSubview(composerRow)
        composerRow.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            commentsHeader.topAnchor.constraint(equalTo: commentsRoot.topAnchor),
            commentsHeader.leadingAnchor.constraint(equalTo: commentsRoot.leadingAnchor),
            commentsHeader.trailingAnchor.constraint(equalTo: commentsRoot.trailingAnchor),
            commentsScroll.topAnchor.constraint(equalTo: commentsHeader.bottomAnchor, constant: 6),
            commentsScroll.leadingAnchor.constraint(equalTo: commentsRoot.leadingAnchor),
            commentsScroll.trailingAnchor.constraint(equalTo: commentsRoot.trailingAnchor),
            commentsScroll.bottomAnchor.constraint(equalTo: composerRow.topAnchor, constant: -6),
            composerRow.leadingAnchor.constraint(equalTo: commentsRoot.leadingAnchor),
            composerRow.trailingAnchor.constraint(equalTo: commentsRoot.trailingAnchor),
            composerRow.bottomAnchor.constraint(equalTo: commentsRoot.bottomAnchor),
            // Same stack-stretch guard as the actions row: pin height
            // so the comments scroll area gets the leftover space.
            composerRow.heightAnchor.constraint(equalToConstant: 58),
        ])

        let tabContainer = NSView()
        // Required: without this, tabContainer keeps autoresizing-mask
        // layout (frame 0x0) and the solver breaks its leading/trailing/
        // top/bottom constraints below. That was the detail-window
        // collapse: container 0x0, header label absorbing all height.
        tabContainer.translatesAutoresizingMaskIntoConstraints = false
        root.addSubview(tabContainer)
        tabViews = [overviewScroll, diffScroll, commentsRoot]
        for (i, v) in tabViews.enumerated() {
            v.isHidden = i != 0
            tabContainer.addSubview(v)
            v.pinToSuperview()
        }

        NSLayoutConstraint.activate([
            detailTitle.topAnchor.constraint(equalTo: root.topAnchor, constant: 12),
            detailTitle.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            detailTitle.trailingAnchor.constraint(equalTo: detailCloseButton.leadingAnchor, constant: -8),
            detailCloseButton.topAnchor.constraint(equalTo: root.topAnchor, constant: 10),
            detailCloseButton.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -12),
            detailCloseButton.widthAnchor.constraint(equalToConstant: 24),
            detailCloseButton.heightAnchor.constraint(equalToConstant: 24),
            pillRow.topAnchor.constraint(equalTo: detailTitle.bottomAnchor, constant: 8),
            pillRow.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            // Trailing width is required: without it the wrapping sub
            // label's height is ambiguous and the stack inflated to
            // ~556pt, pushing tabContainer to 0x0 (old sheet bug).
            pillRow.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -14),
            pillRow.heightAnchor.constraint(equalToConstant: 20),
            arow.topAnchor.constraint(equalTo: pillRow.bottomAnchor, constant: 8),
            arow.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            arow.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -14),
            // Explicit height required: as a horizontal stack in a
            // top-to-bottom chain ending at root.bottom, arow absorbed
            // all leftover height (627pt measured), pushing the tab
            // segment and tab container off-layout.
            arow.heightAnchor.constraint(equalToConstant: 28),
            arow2.topAnchor.constraint(equalTo: arow.bottomAnchor, constant: 8),
            arow2.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            arow2.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -14),
            arow2.heightAnchor.constraint(equalToConstant: 28),
            tabSegment.topAnchor.constraint(equalTo: arow2.bottomAnchor, constant: 8),
            tabSegment.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            tabSegment.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -14),
            tabContainer.topAnchor.constraint(equalTo: tabSegment.bottomAnchor, constant: 8),
            tabContainer.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            tabContainer.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -14),
            tabContainer.bottomAnchor.constraint(equalTo: root.bottomAnchor, constant: -12),
        ])
        return root
    }

    // MARK: - Menu / actions

    func buildMenu() {
        let main = NSMenu()
        let appItem = NSMenuItem()
        let appMenu = NSMenu()
        appMenu.addItem(NSMenuItem(title: "About pr-manager", action: #selector(NSApplication.orderFrontStandardAboutPanel(_:)), keyEquivalent: ""))
        appMenu.addItem(.separator())
        appMenu.addItem(NSMenuItem(title: "Quit pr-manager", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q"))
        appItem.submenu = appMenu
        main.addItem(appItem)

        let prItem = NSMenuItem(title: "PR", action: nil, keyEquivalent: "")
        let prMenu = NSMenu()
        let refresh = NSMenuItem(title: "Refresh", action: #selector(refreshClicked), keyEquivalent: "r")
        refresh.target = self
        prMenu.addItem(refresh)
        let poll = NSMenuItem(title: "Poll Daemon Now", action: #selector(pollClicked), keyEquivalent: ".")
        poll.target = self
        prMenu.addItem(poll)
        let open = NSMenuItem(title: "Open in Browser", action: #selector(openClicked), keyEquivalent: "o")
        open.target = self
        prMenu.addItem(open)
        prMenuActionItems.append(open)

        func selItem(_ title: String, _ sel: Selector) -> NSMenuItem {
            let it = NSMenuItem(title: title, action: sel, keyEquivalent: "")
            it.target = self
            prMenuActionItems.append(it)
            return it
        }
        prMenu.addItem(.separator())
        let ovItem = selItem("Show Overview…", #selector(showOverviewClicked)); ovItem.keyEquivalent = "1"
        prMenu.addItem(ovItem)
        let diffItem = selItem("Show Diff…", #selector(showDiffClicked)); diffItem.keyEquivalent = "2"
        prMenu.addItem(diffItem)
        let comItem = selItem("Show Comments…", #selector(showCommentsClicked)); comItem.keyEquivalent = "3"
        prMenu.addItem(comItem)
        let toggleItem = NSMenuItem(title: "Toggle Detail Pane", action: #selector(toggleDetailClicked), keyEquivalent: "\\")
        toggleItem.target = self
        prMenu.addItem(toggleItem)
        prMenu.addItem(.separator())
        prMenu.addItem(selItem("Approve…", #selector(approveClicked)))
        prMenu.addItem(selItem("Re-request Review", #selector(rerequestClicked)))
        prMenu.addItem(selItem("Merge…", #selector(mergeClicked)))
        prMenu.addItem(.separator())

        let markMenuItem = NSMenuItem(title: "Mark", action: nil, keyEquivalent: "")
        let markMenu = NSMenu()
        for (t, s) in [("Self-reviewed", #selector(markSelfClicked)), ("Team Asked", #selector(markTeamClicked)), ("Unset Self-reviewed", #selector(unsetSelfClicked))] as [(String, Selector)] {
            let it = NSMenuItem(title: t, action: s, keyEquivalent: "")
            it.target = self
            markMenu.addItem(it)
        }
        markMenuItem.submenu = markMenu
        prMenuActionItems.append(markMenuItem)
        prMenu.addItem(markMenuItem)

        let snoozeMenuItem = NSMenuItem(title: "Snooze", action: nil, keyEquivalent: "")
        let snoozeMenu = NSMenu()
        for d in ["30m", "24h", "2d", "1w"] {
            let it = NSMenuItem(title: d, action: #selector(snoozeDurClicked), keyEquivalent: "")
            it.target = self
            snoozeMenu.addItem(it)
        }
        snoozeMenu.addItem(.separator())
        let uns = NSMenuItem(title: "Unsnooze", action: #selector(unsnoozeClicked), keyEquivalent: "")
        uns.target = self
        snoozeMenu.addItem(uns)
        snoozeMenuItem.submenu = snoozeMenu
        prMenuActionItems.append(snoozeMenuItem)
        prMenu.addItem(snoozeMenuItem)

        prItem.submenu = prMenu
        main.addItem(prItem)
        app.mainMenu = main
    }

    @objc func refreshClicked() { vm.reload() }
    @objc func pollClicked() { vm.pollNow() }
    @objc func searchChanged() {
        vm.search = searchField.stringValue
        prTable.reloadData()
    }
    @objc func prDoubleClicked() { vm.openSelected() }
    @objc func openClicked() { vm.openSelected() }
    @objc func rerequestClicked() {
        guard let pr = vm.selectedPR else { return }
        vm.perform("Re-requested") { try $0.rerequest(pr.ref) }
    }
    @objc func approveClicked() { presentApproveSheet() }
    @objc func mergeClicked() {
        guard let pr = vm.selectedPR else { return }
        let alert = NSAlert()
        alert.alertStyle = .critical
        alert.messageText = "Merge \(pr.ref)?"
        alert.informativeText = "Runs pr-manager pr merge --yes. Live preflight blocks unsafe merges (CI, conflicts, unresolved threads, stack) and shows the reason."
        alert.addButton(withTitle: "Merge")
        alert.addButton(withTitle: "Cancel")
        if alert.runModal() == .alertFirstButtonReturn {
            vm.perform("Merged") { try $0.merge(pr.ref) }
        }
    }
    @objc func markSelected(sender: NSPopUpButton) {
        guard let pr = vm.selectedPR, let title = sender.selectedItem?.title else { return }
        switch title {
        case "Self-reviewed": vm.perform("Marked self-reviewed") { try $0.markSelfReviewed(pr.ref, unset: false) }
        case "Team asked": vm.perform("Marked team-asked") { try $0.markTeamAsked(pr.ref) }
        case "Unset self-reviewed": vm.perform("Unset self-reviewed") { try $0.markSelfReviewed(pr.ref, unset: true) }
        default: break
        }
    }
    @objc func snoozeSelected(sender: NSPopUpButton) {
        guard let pr = vm.selectedPR, let title = sender.selectedItem?.title else { return }
        if title == "Unsnooze" {
            vm.perform("Unsnoozed") { try $0.unsnooze(pr.ref) }
        } else if title != "—" {
            vm.perform("Snoozed") { try $0.snooze(pr.ref, duration: title) }
        }
    }
    @objc func tabChanged() {
        let idx = tabSegment.selectedSegment
        vm.detailTab = DetailTab(rawValue: idx) ?? .overview
        for (i, v) in tabViews.enumerated() { v.isHidden = i != idx }
        if vm.detailTab == .diff { vm.loadDiff() }
        if vm.detailTab == .comments { vm.loadComments() }
        refreshDetailTabContent()
    }
    @objc func showOverviewClicked() { showDetailTab(.overview) }
    @objc func showDiffClicked() { showDetailTab(.diff) }
    @objc func showCommentsClicked() { showDetailTab(.comments) }
    @objc func markSelfClicked() {
        guard let pr = vm.selectedPR else { return }
        vm.perform("Marked self-reviewed") { try $0.markSelfReviewed(pr.ref, unset: false) }
    }
    @objc func markTeamClicked() {
        guard let pr = vm.selectedPR else { return }
        vm.perform("Marked team-asked") { try $0.markTeamAsked(pr.ref) }
    }
    @objc func unsetSelfClicked() {
        guard let pr = vm.selectedPR else { return }
        vm.perform("Unset self-reviewed") { try $0.markSelfReviewed(pr.ref, unset: true) }
    }
    @objc func snoozeDurClicked(sender: NSMenuItem) {
        guard let pr = vm.selectedPR else { return }
        vm.perform("Snoozed") { try $0.snooze(pr.ref, duration: sender.title) }
    }
    @objc func unsnoozeClicked() {
        guard let pr = vm.selectedPR else { return }
        vm.perform("Unsnoozed") { try $0.unsnooze(pr.ref) }
    }

    /// Switch the docked detail pane to a tab. One detail surface:
    /// buildDetail owns header, tabs and content; no separate detail
    /// window, no duplicated chrome.
    func showDetailTab(_ tab: DetailTab) {
        openDetailPane()
        vm.detailTab = tab
        if vm.detail == nil { vm.loadDetail() }
        tabSegment.selectedSegment = tab.rawValue
        for (i, v) in tabViews.enumerated() { v.isHidden = i != tab.rawValue }
        if tab == .diff { vm.loadDiff() }
        if tab == .comments { vm.loadComments() }
        refreshDetailTabContent()
    }

    func prContextMenu(row: Int) -> NSMenu? {
        guard row >= 0, row < vm.filteredPRs.count else { return nil }
        let pr = vm.filteredPRs[row]
        let menu = NSMenu()
        func item(_ title: String, _ sel: Selector) -> NSMenuItem {
            let it = NSMenuItem(title: title, action: sel, keyEquivalent: "")
            it.target = self
            return it
        }
        menu.addItem(item("Open in Browser", #selector(openClicked)))
        menu.addItem(.separator())
        menu.addItem(item("Show Overview…", #selector(showOverviewClicked)))
        menu.addItem(item("Show Diff…", #selector(showDiffClicked)))
        menu.addItem(item("Show Comments…", #selector(showCommentsClicked)))
        menu.addItem(.separator())
        menu.addItem(item("Approve…", #selector(approveClicked)))
        menu.addItem(item("Re-request Review", #selector(rerequestClicked)))
        menu.addItem(item("Merge…", #selector(mergeClicked)))
        menu.addItem(.separator())
        let markItem = NSMenuItem(title: "Mark", action: nil, keyEquivalent: "")
        let markMenu = NSMenu()
        markMenu.addItem(item("Self-reviewed", #selector(markSelfClicked)))
        markMenu.addItem(item("Team Asked", #selector(markTeamClicked)))
        markMenu.addItem(item("Unset Self-reviewed", #selector(unsetSelfClicked)))
        markItem.submenu = markMenu
        menu.addItem(markItem)
        let snoozeItem = NSMenuItem(title: "Snooze", action: nil, keyEquivalent: "")
        let snoozeMenu = NSMenu()
        for d in ["30m", "24h", "2d", "1w"] {
            snoozeMenu.addItem(item(d, #selector(snoozeDurClicked)))
        }
        snoozeMenu.addItem(.separator())
        snoozeMenu.addItem(item("Unsnooze", #selector(unsnoozeClicked)))
        snoozeItem.submenu = snoozeMenu
        menu.addItem(snoozeItem)
        _ = pr
        return menu
    }

    @objc func postCommentClicked() {
        guard let pr = vm.selectedPR else { return }
        let body = commentComposer.string.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !body.isEmpty else { return }
        commentComposer.string = ""
        vm.perform("Commented") { try $0.comment(pr.ref, body: body) }
    }
    @objc func approveSheetOK() {
        guard let pr = vm.selectedPR else { dismissApprove(); return }
        let body = approveText.string.trimmingCharacters(in: .whitespacesAndNewlines)
        dismissApprove()
        vm.perform("Approved") { try $0.approve(pr.ref, body: body.isEmpty ? nil : body) }
    }
    @objc func approveSheetCancel() { dismissApprove() }
    @objc func replyClicked(sender: NSButton) {
        guard let tid = replyThreadId, let pr = vm.selectedPR else { return }
        // Reply text lives in the card's textview tagged 777.
        if let tv = findReplyTextView() {
            let body = tv.string.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !body.isEmpty else { return }
            replyThreadId = nil
            vm.perform("Replied") { try $0.reply(pr.ref, thread: tid, body: body) }
        }
    }
    @objc func replyToggleClicked(sender: NSButton) {
        replyThreadId = sender.identifier?.rawValue
        refreshComments()
    }
    @objc func refreshDiffClicked() { vm.diff = nil; vm.loadDiff(); refreshDetailTabContent() }
    @objc func refreshCommentsClicked() { vm.comments = nil; vm.loadComments() }

    func findReplyTextView() -> NSTextView? {
        func search(_ v: NSView) -> NSTextView? {
            if let tv = v as? NSTextView, tv.identifier?.rawValue == "reply777" { return tv }
            for s in v.subviews { if let f = search(s) { return f } }
            return nil
        }
        return commentsStack.subviews.compactMap { search($0) }.first
    }

    func presentApproveSheet() {
        guard let pr = vm.selectedPR else { return }
        let sheet = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 480, height: 250), styleMask: [.titled], backing: .buffered, defer: false)
        sheet.title = "Approve \(pr.ref)"
        let root = NSStackView()
        root.orientation = .vertical
        root.spacing = 10
        root.edgeInsets = NSEdgeInsets(top: 14, left: 14, bottom: 14, right: 14)
        root.translatesAutoresizingMaskIntoConstraints = false
        approveText = NSTextView()
        approveText.font = .systemFont(ofSize: 13)
        approveText.isRichText = false
        approveText.frame = NSRect(x: 0, y: 0, width: 452, height: 140)
        approveText.drawsBackground = true
        approveText.backgroundColor = NSColor.textBackgroundColor
        approveText.textContainerInset = NSSize(width: 6, height: 6)
        approveText.heightAnchor.constraint(equalToConstant: 140).isActive = true
        let ok = NSButton(title: "Approve", target: self, action: #selector(approveSheetOK))
        ok.keyEquivalent = "\r"
        let cancel = NSButton(title: "Cancel", target: self, action: #selector(approveSheetCancel))
        cancel.keyEquivalent = "\u{1b}"
        let row = NSStackView(views: [NSView(), cancel, ok])
        row.orientation = .horizontal
        row.spacing = 8
        root.addArrangedSubview(label("Optional approval body (goes by --body-file):", size: 13))
        root.addArrangedSubview(approveText)
        root.addArrangedSubview(row)
        sheet.contentView?.addSubview(root)
        root.pinToSuperview()
        approveSheet = sheet
        window.beginSheet(sheet)
    }

    func dismissApprove() {
        guard let s = approveSheet else { return }
        window.endSheet(s)
        approveSheet = nil
    }

    // MARK: - Refresh UI

    func refreshUI() {
        sidebarTable.reloadData()
        prTable.reloadData()
        // Restore PR selection by url after reload (no delegate fire).
        programmatic = true
        if let sel = vm.selectedPR, let idx = vm.filteredPRs.firstIndex(where: { $0.url == sel.url }) {
            prTable.selectRowIndexes(IndexSet(integer: idx), byExtendingSelection: false)
        }
        if let f = vm.selectedFeature, let idx = vm.features.firstIndex(where: { $0.name == f }) {
            sidebarTable.selectRowIndexes(IndexSet(integer: idx + 1), byExtendingSelection: false)
        }
        programmatic = false

        // Banner (height 0 collapses it; hidden views still take space
        // in anchor layout, so drive the constraint, not isHidden)
        if !vm.binaryFound {
            bannerBox.fillColor = NSColor.systemRed.withAlphaComponent(0.18)
            bannerLabel.stringValue = "pr-manager binary not found. Set PR_MANAGER_BIN or place pr-manager beside this app."
            bannerBox.layoutSubtreeIfNeeded()
            bannerHeight.constant = bannerLabel.fittingSize.height + 10
        } else if vm.freshness?.stale == true {
            bannerBox.fillColor = NSColor.systemOrange.withAlphaComponent(0.18)
            bannerLabel.stringValue = staleText
            bannerBox.layoutSubtreeIfNeeded()
            bannerHeight.constant = bannerLabel.fittingSize.height + 10
        } else {
            bannerHeight.constant = 0
        }

        footerLabel.stringValue = "\(vm.readyCount) ready · \(vm.blockedCount) blocked · polled \(ageString(vm.freshness?.generatedAt))"
        for item in prMenuActionItems { item.isEnabled = vm.selectedPR != nil }
        daemonLabel.stringValue = vm.daemon?.running == true ? "daemon ●" : "daemon ○"
        daemonLabel.textColor = vm.daemon?.running == true ? .systemGreen : .secondaryLabelColor
        if vm.loading { footerLabel.stringValue += " · loading…" }

        refreshDetail()

        if let e = vm.errorMessage, e != lastErrorShown {
            lastErrorShown = e
            vm.errorMessage = nil
            let a = NSAlert()
            a.alertStyle = .warning
            a.messageText = "Error"
            a.informativeText = e
            a.addButton(withTitle: "OK")
            a.runModal()
        }
        if let n = vm.notice, n != lastNoticeShown {
            lastNoticeShown = n
            vm.notice = nil
            footerLabel.stringValue = n
        }
    }

    var staleText: String {
        let f = vm.freshness
        if let err = f?.pollError, !err.isEmpty {
            return "⚠ Daemon stale — last poll \(ageString(f?.generatedAt)) (gh error: \(err))"
        }
        if f?.generatedAt == nil { return "⚠ Daemon stale — never polled" }
        return "⚠ Daemon stale — last poll \(ageString(f?.generatedAt)) (older than 3× poll interval \(f?.pollIntervalSeconds ?? 0)s)"
    }

    // MARK: - Detail refresh (implemented in DetailView.swift extension)

    // MARK: - Table data source

    func numberOfRows(in tableView: NSTableView) -> Int {
        tableView === sidebarTable ? vm.features.count + 1 : vm.filteredPRs.count
    }

    func tableView(_ tableView: NSTableView, viewFor tableColumn: NSTableColumn?, row: Int) -> NSView? {
        if tableView === sidebarTable {
            let id = NSUserInterfaceItemIdentifier("side")
            var v = tableView.makeView(withIdentifier: id, owner: self) as? NSView
            if v == nil { v = makeSidebarCell(id) }
            guard let v else { return nil }
            configureSidebarCell(v, row: row)
            return v
        }
        let id = NSUserInterfaceItemIdentifier("pr")
        var v = tableView.makeView(withIdentifier: id, owner: self) as? NSView
        if v == nil { v = makePRCell(id) }
        guard let v else { return nil }
        configurePRCell(v, row: row)
        return v
    }

    func makeSidebarCell(_ id: NSUserInterfaceItemIdentifier) -> NSView {
        let holder = NSView()
        holder.identifier = id
        let name = label("", size: 13, bold: false)
        name.tag = 1
        name.maximumNumberOfLines = 1
        name.lineBreakMode = .byTruncatingTail
        let sub = label("", size: 11, color: .secondaryLabelColor)
        sub.tag = 2
        sub.maximumNumberOfLines = 1
        sub.lineBreakMode = .byTruncatingTail
        let stack = vstack([name, sub], spacing: 1, insets: NSEdgeInsets(top: 4, left: 8, bottom: 4, right: 8))
        for sv in stack.arrangedSubviews {
            sv.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -16).isActive = true
        }
        holder.addSubview(stack)
        stack.pinToSuperview()
        return holder
    }

    func configureSidebarCell(_ v: NSView, row: Int) {
        guard let name = v.viewWithTag(1) as? NSTextField, let sub = v.viewWithTag(2) as? NSTextField else { return }
        if row == 0 {
            name.stringValue = "All PRs (\(vm.totalCount))"
            sub.stringValue = vm.features.isEmpty ? "" : "\(vm.features.count) features"
        } else {
            let f = vm.features[row - 1]
            name.stringValue = f.name
            let w = f.worstStatus ?? ""
            sub.stringValue = "\(f.openCount ?? 0)/\(f.prCount ?? f.allPRs.count) open" + (w.isEmpty || w == "unknown" ? "" : " · \(statusLabel(w))")
        }
    }

    func makePRCell(_ id: NSUserInterfaceItemIdentifier) -> NSView {
        let holder = NSView()
        holder.identifier = id
        let title = label("", size: 13, bold: true)
        title.tag = 1
        title.maximumNumberOfLines = 2
        title.lineBreakMode = .byWordWrapping
        title.setContentHuggingPriority(.defaultLow, for: .horizontal)
        title.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        let mid = NSStackView()
        mid.orientation = .horizontal
        mid.spacing = 6
        let pill = pillField("")
        pill.tag = 2
        let repo = label("", size: 11, color: .secondaryLabelColor)
        repo.tag = 3
        mid.addArrangedSubview(pill)
        mid.addArrangedSubview(repo)
        let meta = label("", size: 11, color: .secondaryLabelColor)
        meta.tag = 4
        let icon = label("", size: 13, bold: true)
        icon.tag = 5
        icon.alignment = .center
        icon.widthAnchor.constraint(equalToConstant: 18).isActive = true
        let top = NSStackView(views: [icon, title])
        top.orientation = .horizontal
        top.alignment = .top
        top.spacing = 6
        let stack = vstack([top, mid, meta], spacing: 3, insets: NSEdgeInsets(top: 5, left: 8, bottom: 5, right: 8))
        for sv in stack.arrangedSubviews {
            sv.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -16).isActive = true
        }
        holder.addSubview(stack)
        stack.pinToSuperview()
        return holder
    }

    func configurePRCell(_ v: NSView, row: Int) {
        let prs = vm.filteredPRs
        guard row < prs.count else { return }
        let pr = prs[row]
        guard let title = v.viewWithTag(1) as? NSTextField,
              let pill = v.viewWithTag(2) as? NSTextField,
              let repo = v.viewWithTag(3) as? NSTextField,
              let meta = v.viewWithTag(4) as? NSTextField,
              let icon = v.viewWithTag(5) as? NSTextField else { return }
        title.stringValue = "#\(pr.number) \(pr.title)"
        setPill(pill, status: pr.status)
        repo.stringValue = pr.repo
        let g = ciGlyph(pr.ciCategory)
        icon.stringValue = g.0
        icon.textColor = g.1
        var parts: [String] = []
        if let st = pr.stack, let tot = pr.stackTotal, tot > 1 { parts.append("stack \(st)/\(tot)") }
        if pr.stackBlocked == true { parts.append("⛔ blocked by #\(pr.blockedBy ?? 0)") }
        if (pr.unresolvedCount ?? 0) > 0 { parts.append("💬 \(pr.unresolvedCount ?? 0)") }
        if pr.selfReviewedAt != nil { parts.append("self-reviewed") }
        if pr.teamAskedAt != nil { parts.append("team-asked") }
        if pr.snoozed == true { parts.append("snoozed") }
        if let w = pr.waitingSince { parts.append("waiting \(ageString(w))") }
        if let revs = pr.reviewers, !revs.isEmpty { parts.append(revs.prefix(3).joined(separator: ", ") + (revs.count > 3 ? " +\(revs.count - 3)" : "")) }
        meta.stringValue = parts.joined(separator: " · ")
    }

    func tableViewSelectionDidChange(_ notification: Notification) {
        if programmatic { return }
        guard let tv = notification.object as? NSTableView else { return }
        if tv === sidebarTable {
            let row = tv.selectedRow
            if row == 0 {
                if vm.selectedFeature != nil { vm.selectedFeature = nil; vm.selectedPR = nil; vm.detail = nil; refreshUI() }
            } else if row > 0, row - 1 < vm.features.count {
                let name = vm.features[row - 1].name
                if vm.selectedFeature != name {
                    vm.selectedFeature = name; vm.selectedPR = nil; vm.detail = nil; refreshUI()
                }
            }
        } else if tv === prTable {
            let row = tv.selectedRow
            let prs = vm.filteredPRs
            if row >= 0, row < prs.count, vm.selectedPR?.url != prs[row].url {
                vm.selectPR(prs[row])
            }
            if row >= 0, row < prs.count { openDetailPane() }
        }
    }
}

// NSTableView subclass that supplies a per-row context menu.
// AppKit has no menuForRow delegate; menu(for:) on the view is the hook.
final class PRTableView: NSTableView {
    weak var menuHandler: MainController?

    // Clicking a row always (re)opens the detail pane, even when the
    // row was already selected and no selection-change fires.
    override func mouseDown(with event: NSEvent) {
        super.mouseDown(with: event)
        guard let handler = menuHandler else { return }
        let pt = convert(event.locationInWindow, from: nil)
        if row(at: pt) >= 0 { handler.openDetailPane() }
    }

    override func menu(for event: NSEvent) -> NSMenu? {
        let pt = convert(event.locationInWindow, from: nil)
        let row = row(at: pt)
        guard row >= 0, let handler = menuHandler else { return super.menu(for: event) }
        selectRowIndexes(IndexSet(integer: row), byExtendingSelection: false)
        if let pr = handler.vm.filteredPRs[safe: row], handler.vm.selectedPR?.url != pr.url {
            handler.vm.selectPR(pr)
        }
        handler.openDetailPane()
        return handler.prContextMenu(row: row)
    }
}

extension Array {
    subscript(safe index: Int) -> Element? {
        indices.contains(index) ? self[index] : nil
    }
}
