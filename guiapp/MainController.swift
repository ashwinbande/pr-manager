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
    var diffTable: NSTableView!
    var diffStats: NSTextField!
    var diffLines: [String] = []
    var commentsTable: NSTableView!
    var commentsEmptyLabel: NSTextField!
    var commentsHeights: [String: CGFloat] = [:]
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
    var bellButton: NSButton!
    var drawerView: NSView!
    var notifTable: NSTableView!
    var notifHeights: [String: CGFloat] = [:]
    var notifScroll: NSScrollView!
    var notifHeader: NSTextField!
    var notifStatus: NSTextField!
    var detailHiddenByNotif: [(view: NSView, hidden: Bool)] = []
    // Rebuild signatures: refreshUI fires on every poll (30s) and
    // state change; without these, the current tab (and open
    // notifications) rebuild fully each fire — regex markdown
    // parsing for every comment/tile, full diff re-render.
    var overviewSig = ""
    var commentsSig = ""
    var diffSig = ""
    var notifSig = ""
    var prListSig = ""
    var notifEscMonitor: Any?
    var customActionButtons: [NSButton] = []
    var customKeyMonitor: Any?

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
        NotificationCenter.default.addObserver(self, selector: #selector(splitViewDidResizeSubviews(_:)), name: NSSplitView.didResizeSubviewsNotification, object: splitView)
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
        installCustomActionKeyMonitor()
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

    // NOTE: AppKit declares these with CGFloat. Int here silently
    // fails to match the optional delegate requirement (swiftc
    // "nearly matches" warning), so NSSplitView never calls them
    // during divider drags and the detail pane could be dragged
    // far below detailMinWidth. Keep CGFloat exactly.
    func splitView(_ splitView: NSSplitView, constrainMinCoordinate proposedMinimumPosition: CGFloat, ofSubviewAt dividerIndex: Int) -> CGFloat {
        if dividerIndex == 0 { return sidebarMinWidth }
        // Divider 1 minimum: current sidebar width + list minimum.
        // Hidden detail: pin at edge.
        guard detailVisible else { return splitView.bounds.width }
        var sidebarW = splitView.subviews.first?.frame.width ?? 0
        if sidebarW <= 0 { sidebarW = sidebarMinWidth }
        sidebarW = min(max(sidebarW, sidebarMinWidth), sidebarMaxWidth)
        return sidebarW + splitView.dividerThickness + listMinWidth
    }

    func splitView(_ splitView: NSSplitView, constrainMaxCoordinate proposedMaximumPosition: CGFloat, ofSubviewAt dividerIndex: Int) -> CGFloat {
        if dividerIndex == 0 { return sidebarMaxWidth }
        // Divider 1 maximum keeps the detail pane at its fixed
        // minimum: detail x = position + divider thickness.
        guard detailVisible else { return splitView.bounds.width }
        return splitView.bounds.width - splitView.dividerThickness - detailMinWidth
    }

    var enforcingSplitResize = false

    /// Backstop clamp. Divider drags set subview frames directly
    /// and post this notification; resizeSubviewsWithOldSize is
    /// not reliably re-entered mid-drag, so re-run our sizing
    /// here whenever a pane violates its bounds.
    @objc func splitViewDidResizeSubviews(_ notification: Notification) {
        guard !enforcingSplitResize, splitView != nil, splitView.subviews.count == 3 else { return }
        let w = splitView.bounds.width
        guard w > 0 else { return }
        let sidebarW = splitView.subviews[0].frame.width
        let listW = splitView.subviews[1].frame.width
        let detailW = splitView.subviews[2].frame.width
        var violated = sidebarW < sidebarMinWidth - 0.5 || sidebarW > sidebarMaxWidth + 0.5
        if detailVisible && detailW < detailMinWidth - 0.5 { violated = true }
        if detailVisible && detailW > detailMaxWidth + 0.5 { violated = true }
        // List minimum only enforceable when the window is wide
        // enough for all three minimums (window minSize normally
        // guarantees this; resizeSubviews cascades otherwise).
        if detailVisible && w >= sidebarMinWidth + listMinWidth + detailMinWidth && listW < listMinWidth - 0.5 { violated = true }
        guard violated else { return }
        enforcingSplitResize = true
        splitView(splitView, resizeSubviewsWithOldSize: splitView.bounds.size)
        enforcingSplitResize = false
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
            // Detail yields down to its minimum before the list
            // yields: detailMinWidth is a hard floor. The list
            // only shrinks below listMinWidth when the window is
            // narrower than sidebar+list+detail minimums combined.
            if overflow > 0 && detailVisible {
                let cut = min(overflow, detailW - detailMinWidth)
                detailW -= cut
                overflow -= cut
            }
            if overflow > 0 {
                listW = max(0, listW - overflow)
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
        if !visible, drawerView != nil, !drawerView.isHidden { closeNotificationsPopover() }
        if !visible, let root = detailRoot, root.frame.width >= detailMinWidth {
            detailWidth = min(max(root.frame.width, detailMinWidth), detailMaxWidth)
        }
        detailVisible = visible
        detailToggleButton?.toolTip = visible ? "Hide detail pane" : "Show detail pane"
        // adjustSubviews alone did not re-run sizing with unchanged
        // bounds (close click measured as noop); drive divider and
        // delegate resize explicitly.
        if visible {
            detailWidth = min(max(detailWidth, detailMinWidth), detailMaxWidth)
            splitView.setPosition(splitView.bounds.width - detailWidth, ofDividerAt: 1)
        } else {
            splitView.setPosition(splitView.bounds.width, ofDividerAt: 1)
        }
        splitView.adjustSubviews()
        splitView(splitView, resizeSubviewsWithOldSize: splitView.bounds.size)
        splitView.layoutSubtreeIfNeeded()
    }

    func openDetailPane() {
        // Selecting a PR or a tab returns the pane to detail content.
        if drawerView != nil, !drawerView.isHidden { closeNotificationsPopover() }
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
        bellButton = NSButton(image: NSImage(systemSymbolName: "bell", accessibilityDescription: "Notifications")!, target: self, action: #selector(notificationsClicked))
        bellButton.bezelStyle = .rounded
        bellButton.imagePosition = .imageLeading
        bellButton.title = "…"
        bellButton.toolTip = "Notifications"
        bellButton.setAccessibilityLabel("Notifications")
        bellButton.setAccessibilityHelp("Show notifications")
        let srow = NSStackView(views: [searchField, refresh, bellButton, detailToggleButton])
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

        // Diff tab. Virtualized line table: only visible lines exist
        // (NSTextView laid out every line: 200 KB patch cost +22 MB).
        // Long lines clip at pane edge (no wrap, as before).
        let diffRoot = NSView()
        diffRoot.translatesAutoresizingMaskIntoConstraints = false
        diffStats = label("", size: 12, color: .secondaryLabelColor, bold: true)
        diffStats.font = .monospacedSystemFont(ofSize: 12, weight: .semibold)
        let dt = NSTableView()
        diffTable = dt
        dt.headerView = nil
        dt.selectionHighlightStyle = .none
        dt.intercellSpacing = NSSize(width: 0, height: 0)
        dt.rowHeight = 17
        dt.dataSource = self
        dt.delegate = self
        let dcol = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("diff"))
        dcol.width = 600
        dcol.minWidth = 200
        dcol.resizingMask = [.autoresizingMask]
        dt.addTableColumn(dcol)
        diffScroll = scrollView(with: dt)
        diffScroll.drawsBackground = true
        diffScroll.backgroundColor = .textBackgroundColor
        diffRoot.addSubview(diffStats)
        diffRoot.addSubview(diffScroll)
        NSLayoutConstraint.activate([
            diffStats.topAnchor.constraint(equalTo: diffRoot.topAnchor),
            diffStats.leadingAnchor.constraint(equalTo: diffRoot.leadingAnchor, constant: 10),
            diffStats.trailingAnchor.constraint(equalTo: diffRoot.trailingAnchor, constant: -10),
            diffStats.heightAnchor.constraint(equalToConstant: 18),
            diffScroll.topAnchor.constraint(equalTo: diffStats.bottomAnchor, constant: 6),
            diffScroll.leadingAnchor.constraint(equalTo: diffRoot.leadingAnchor),
            diffScroll.trailingAnchor.constraint(equalTo: diffRoot.trailingAnchor),
            diffScroll.bottomAnchor.constraint(equalTo: diffRoot.bottomAnchor),
        ])

        // Comments tab. Virtualized table of comment cards: only
        // visible cards exist (stack kept all 33 alive, ~17 MB).
        commentsHeader = label("", size: 12, color: .secondaryLabelColor, bold: true)
        let ct = NSTableView()
        commentsTable = ct
        ct.headerView = nil
        ct.selectionHighlightStyle = .none
        ct.intercellSpacing = NSSize(width: 0, height: 0)
        ct.dataSource = self
        ct.delegate = self
        let ccol = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("comments"))
        ccol.width = 600
        ccol.minWidth = 200
        ccol.resizingMask = [.autoresizingMask]
        ct.addTableColumn(ccol)
        commentsEmptyLabel = label("", size: 13, color: .secondaryLabelColor)
        commentsEmptyLabel.isHidden = true
        commentsScroll = scrollView(with: ct)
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
        commentsRoot.addSubview(commentsEmptyLabel)
        commentsRoot.addSubview(composerRow)
        composerRow.translatesAutoresizingMaskIntoConstraints = false
        NSLayoutConstraint.activate([
            commentsHeader.topAnchor.constraint(equalTo: commentsRoot.topAnchor),
            commentsHeader.leadingAnchor.constraint(equalTo: commentsRoot.leadingAnchor),
            commentsHeader.trailingAnchor.constraint(equalTo: commentsRoot.trailingAnchor),
            commentsEmptyLabel.topAnchor.constraint(equalTo: commentsHeader.bottomAnchor, constant: 8),
            commentsEmptyLabel.leadingAnchor.constraint(equalTo: commentsRoot.leadingAnchor, constant: 8),
            commentsEmptyLabel.trailingAnchor.constraint(equalTo: commentsRoot.trailingAnchor, constant: -8),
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
        tabViews = [overviewScroll, diffRoot, commentsRoot]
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
        let notifItem = NSMenuItem(title: "Notifications…", action: #selector(notificationsClicked), keyEquivalent: "n")
        notifItem.target = self
        prMenu.addItem(notifItem)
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

    // MARK: - Custom actions (TUI `u` menu analogue)
    // Config has no per-action key binding, so buttons are the trigger.
    // Plain `u` (no Cmd/Ctrl/Opt) focuses the custom-actions section
    // when focus is not in a text field. Cmd combos (Cmd+1/2/3, Cmd+\)
    // keep going to the menu untouched.

    func isEditingText() -> Bool {
        guard let fr = window?.firstResponder else { return false }
        if fr is NSTextView || fr is NSTextField { return true }
        // Field editor for search/text fields is an NSTextView too,
        // but guard the known controls + any NSText delegate view.
        if fr === searchField || fr === commentComposer { return true }
        return false
    }

    func installCustomActionKeyMonitor() {
        if customKeyMonitor != nil { return }
        customKeyMonitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] ev in
            guard let self else { return ev }
            let mods = ev.modifierFlags.intersection(.deviceIndependentFlagsMask)
            guard mods == [], ev.charactersIgnoringModifiers == "u" else { return ev }
            guard !self.isEditingText(), self.vm.selectedPR != nil else { return ev }
            self.focusCustomActions()
            return nil
        }
    }

    func focusCustomActions() {
        if vm.detailTab != .overview { showDetailTab(.overview) }
        guard let first = customActionButtons.first(where: { $0.isEnabled }) else {
            vm.notice = "No custom actions for \(vm.selectedPR?.ref ?? "this PR")"
            vm.fire()
            return
        }
        // Scroll overview so the focused button is visible.
        if let superview = first.superview {
            overviewScroll.contentView.scrollToVisible(superview.convert(superview.bounds, to: nil))
        }
        window?.makeFirstResponder(first)
    }

    @objc func customActionClicked(_ sender: NSButton) {
        guard let name = sender.identifier?.rawValue,
              let act = vm.detail?.actions?.actions?.first(where: { $0.name == name }) else { return }
        if act.confirm == true {
            let alert = NSAlert()
            alert.alertStyle = .critical
            alert.messageText = "Run custom action \"\(name)\"?"
            let payload = act.preview.isEmpty ? "(no command preview)" : act.preview
            alert.informativeText = "\(payload)\n\nDaemon runs it in the background."
            alert.addButton(withTitle: "Run action")
            alert.addButton(withTitle: "Cancel")
            if alert.runModal() != .alertFirstButtonReturn { return }
            vm.runCustomAction(name: name, confirmed: true)
        } else {
            vm.runCustomAction(name: name, confirmed: false)
        }
    }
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
        clearInactiveTabContent()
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
        clearInactiveTabContent()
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
        return commentsTable.subviews.compactMap { search($0) }.first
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

    // MARK: - Notifications drawer (TUI N pane parity: read-only history)

    // Notifications replace the detail pane content in place (not an
    // overlay): the drawer is pinned to detailRoot and detail
    // subviews hide while it shows. Close/Esc/bell/PR-click restores
    // the detail content in the same pane slot.
    @objc func notificationsClicked() {
        ensureDrawer()
        guard drawerView != nil else { return }
        if !drawerView.isHidden {
            closeNotificationsPopover()
            return
        }
        openDetailPane()
        vm.loadNotifications()
        refreshNotifContent()
        showNotificationsPane()
        if notifEscMonitor == nil {
            notifEscMonitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] ev in
                if ev.keyCode == 53 { self?.closeNotificationsPopover(); return nil }
                return ev
            }
        }
        DispatchQueue.main.async { [weak self] in
            guard let self, self.notifTable != nil else { return }
            if self.vm.notifications.indices.contains(0) {
                self.notifTable.selectRowIndexes(IndexSet(integer: 0), byExtendingSelection: false)
                self.notifTable.scrollRowToVisible(0)
            }
            self.window?.makeFirstResponder(self.notifTable)
        }
    }

    @objc func closeDrawerClicked() { closeNotificationsPopover() }

    func showNotificationsPane() {
        guard let pane = detailRoot, let drawerView else { return }
        // Overview cards are behind the pane now; drop them (close
        // restores via refreshDetail rebuild).
        clearStack(overviewStack)
        overviewSig = ""
        detailHiddenByNotif = pane.subviews.filter { $0 !== drawerView }.map { (view: $0, hidden: $0.isHidden) }
        for entry in detailHiddenByNotif { entry.view.isHidden = true }
        drawerView.isHidden = false
    }

    func closeNotificationsPopover() {
        if let m = notifEscMonitor { NSEvent.removeMonitor(m); notifEscMonitor = nil }
        drawerView?.isHidden = true
        for entry in detailHiddenByNotif { entry.view.isHidden = entry.hidden }
        detailHiddenByNotif = []
        // Re-derive pill/tab visibility (selection may have changed
        // via the sidebar while notifications were showing).
        if detailTitle != nil { refreshDetail() }
    }

    func ensureDrawer() {
        if drawerView != nil { return }
        guard let pane = detailRoot else { return }
        // Same shell as the detail pane (buildDetail): controlBackground
        // root, 17pt semibold title, 12pt secondary sub, circular close
        // button top-trailing, content in a scroll stack below. Pinned
        // to the detail pane edges so it replaces detail content at
        // the pane width (560-720pt) and full pane height.
        let root = NSView(frame: NSRect(x: 0, y: 0, width: detailMinWidth, height: 480))
        root.translatesAutoresizingMaskIntoConstraints = false
        // Add to pane BEFORE activating root->pane constraints:
        // activating them with no common ancestor hangs the layout loop.
        pane.addSubview(root)
        drawerView = root
        root.wantsLayer = true
        root.layer?.backgroundColor = NSColor.controlBackgroundColor.cgColor
        notifHeader = label("Notifications — last 3 days (read-only)", size: 13, bold: true)
        notifHeader.font = .systemFont(ofSize: 17, weight: .semibold)
        notifHeader.maximumNumberOfLines = 2
        notifHeader.setContentHuggingPriority(.required, for: .vertical)
        notifHeader.setContentCompressionResistancePriority(.required, for: .vertical)
        notifStatus = label("", size: 12, color: .secondaryLabelColor)
        notifStatus.maximumNumberOfLines = 1
        notifStatus.lineBreakMode = .byTruncatingTail
        // Virtualized tile table: only visible tile cells exist
        // (~8), not all 123 claim-everything stack tiles. Cells are
        // NSBox cards styled exactly like comment cards.
        let t = NotifTableView()
        t.notifHandler = self
        notifTable = t
        notifTable.headerView = nil
        notifTable.selectionHighlightStyle = .none
        notifTable.intercellSpacing = NSSize(width: 0, height: 0)
        notifTable.dataSource = self
        notifTable.delegate = self
        let col = NSTableColumn(identifier: NSUserInterfaceItemIdentifier("notif"))
        col.width = detailMinWidth
        col.minWidth = 200
        col.resizingMask = [.autoresizingMask]
        notifTable.addTableColumn(col)
        notifScroll = scrollView(with: notifTable)
        let closeBtn = NSButton(image: NSImage(systemSymbolName: "xmark", accessibilityDescription: "Close notifications")!, target: self, action: #selector(closeDrawerClicked))
        closeBtn.bezelStyle = .circular
        closeBtn.controlSize = .small
        closeBtn.toolTip = "Close notifications (Esc)"
        closeBtn.translatesAutoresizingMaskIntoConstraints = false
        closeBtn.setAccessibilityLabel("Close notifications")
        root.addSubview(notifHeader)
        root.addSubview(notifStatus)
        root.addSubview(notifScroll)
        root.addSubview(closeBtn)
        NSLayoutConstraint.activate([
            closeBtn.topAnchor.constraint(equalTo: root.topAnchor, constant: 10),
            closeBtn.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -12),
            closeBtn.widthAnchor.constraint(equalToConstant: 24),
            closeBtn.heightAnchor.constraint(equalToConstant: 24),
            notifHeader.topAnchor.constraint(equalTo: root.topAnchor, constant: 12),
            notifHeader.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            notifHeader.trailingAnchor.constraint(equalTo: closeBtn.leadingAnchor, constant: -8),
            notifStatus.topAnchor.constraint(equalTo: notifHeader.bottomAnchor, constant: 8),
            notifStatus.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            notifStatus.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -14),
            notifStatus.heightAnchor.constraint(equalToConstant: 20),
            notifScroll.topAnchor.constraint(equalTo: notifStatus.bottomAnchor, constant: 8),
            notifScroll.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 14),
            notifScroll.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -14),
            notifScroll.bottomAnchor.constraint(equalTo: root.bottomAnchor, constant: -12),
            root.topAnchor.constraint(equalTo: pane.topAnchor),
            root.bottomAnchor.constraint(equalTo: pane.bottomAnchor),
            root.leadingAnchor.constraint(equalTo: pane.leadingAnchor),
            root.trailingAnchor.constraint(equalTo: pane.trailingAnchor),
        ])
        root.isHidden = true
        drawerView = root
    }

    func refreshNotifContent() {
        guard notifTable != nil, notifHeader != nil, notifStatus != nil, notifScroll != nil else { return }
        let notifNowSig = "\(vm.notificationsDays)|\(vm.notificationsError ?? "")|" + vm.notifications.map { "\($0.timestamp ?? "")|\($0.title ?? "")|\(($0.body ?? "").hashValue)|\($0.prURL ?? "")|\($0.feature ?? "")|\($0.event ?? "")" }.joined(separator: ";")
        if notifNowSig == notifSig, notifTable.numberOfRows > 0 { return }
        notifSig = notifNowSig
        notifHeights.removeAll()
        notifHeader.stringValue = "Notifications — last \(vm.notificationsDays) days (read-only)"
        if let err = vm.notificationsError, vm.notifications.isEmpty {
            notifStatus.stringValue = "error: \(err)"
            notifScroll.isHidden = true
            return
        }
        if vm.notifications.isEmpty {
            notifStatus.stringValue = "(no notifications in the last \(vm.notificationsDays) days)"
            notifScroll.isHidden = true
            return
        }
        notifStatus.stringValue = "\(vm.notifications.count) notifications"
        notifScroll.isHidden = false
        notifTable.reloadData()
    }

    func notifRowHeight(_ row: Int, width: CGFloat) -> CGFloat {
        guard vm.notifications.indices.contains(row) else { return 62 }
        let key = "\(row)|\(Int(width))"
        if let hit = notifHeights[key] { return hit }
        let n = vm.notifications[row]
        let labelW = max(100, width - 28)
        let title = n.title ?? ""
        let titleFont = NSFont.systemFont(ofSize: 13, weight: .semibold)
        // boundingRect height under-reads NSTextField line height;
        // scale up or the stack clips the first/last body line.
        let titleH = title.isEmpty ? 0 : ceil((title as NSString).boundingRect(with: NSSize(width: labelW, height: 10000), options: [.usesLineFragmentOrigin], attributes: [.font: titleFont]).height) + 4
        let body = n.body ?? ""
        var bodyH: CGFloat = 0
        if !body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            bodyH = richTextHeight(body, width: labelW)
        }
        var h = 10 + 12 + titleH + 15 + 8 + 6 // card insets + title + meta row + cell insets + slack
        if !title.isEmpty { h += 8 }
        if bodyH > 0 { h += 8 + bodyH }
        if notifHeights.count > 1024 { notifHeights.removeAll(keepingCapacity: true) }
        notifHeights[key] = h
        return h
    }

    // One notification tile cell. Style copies commentCard() in
    // DetailView.swift exactly: NSBox card, textBackground fill,
    // corner 10, hairline border, insets 10/12, spacing 8. Title and
    // body word-wrap with no line limit (dynamic row height), so
    // the tile grows instead of truncating. Table reuses cells:
    // only visible tiles exist in memory.
    func makeNotifTileCell(_ id: NSUserInterfaceItemIdentifier) -> NSView {
        let holder = NSView()
        holder.identifier = id
        let card = NSBox()
        card.boxType = .custom
        card.borderWidth = 1
        card.borderColor = NSColor.separatorColor.withAlphaComponent(0.65)
        card.fillColor = NSColor.textBackgroundColor
        card.cornerRadius = 10
        card.titlePosition = .noTitle
        card.translatesAutoresizingMaskIntoConstraints = false
        let title = label("", size: 13, bold: true)
        title.tag = 1
        title.setContentCompressionResistancePriority(.required, for: .vertical)
        let body = richBodyLabel("")
        body.tag = 2
        body.setContentCompressionResistancePriority(.defaultLow, for: .vertical)
        let meta = label("", size: 11, color: .secondaryLabelColor)
        meta.tag = 3
        meta.maximumNumberOfLines = 1
        meta.lineBreakMode = .byTruncatingTail
        meta.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        let age = label("", size: 11, color: .secondaryLabelColor)
        age.tag = 4
        age.setContentHuggingPriority(.required, for: .horizontal)
        let metaRow = hstack([meta, NSView(), age], spacing: 6)
        (metaRow.arrangedSubviews[1] as NSView).widthAnchor.constraint(greaterThanOrEqualToConstant: 8).isActive = true
        let stack = NSStackView()
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 8
        stack.edgeInsets = NSEdgeInsets(top: 10, left: 12, bottom: 12, right: 12)
        stack.translatesAutoresizingMaskIntoConstraints = false
        stack.addArrangedSubview(title)
        title.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -20).isActive = true
        stack.addArrangedSubview(body)
        body.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -20).isActive = true
        stack.addArrangedSubview(metaRow)
        metaRow.widthAnchor.constraint(equalTo: stack.widthAnchor, constant: -20).isActive = true
        card.addSubview(stack)
        stack.pinToSuperview()
        holder.addSubview(card)
        card.pinToSuperview(insets: NSEdgeInsets(top: 4, left: 4, bottom: 4, right: 4))
        // Overlay button: selectable body labels swallow table
        // mouseDowns, so the tile click goes through a button
        // (tag set per row in configure). Same pattern as the
        // old stack tiles.
        let btn = NSButton(title: "", target: self, action: #selector(notifTileClicked))
        btn.identifier = NSUserInterfaceItemIdentifier("notifTileBtn")
        btn.isBordered = false
        btn.translatesAutoresizingMaskIntoConstraints = false
        btn.setAccessibilityLabel("Notification")
        card.addSubview(btn)
        btn.pinToSuperview()
        return holder
    }

    @objc func notifTileClicked(sender: NSButton) {
        openNotification(at: sender.tag)
    }

    func configureNotifTileCell(_ v: NSView, row: Int) {
        guard vm.notifications.indices.contains(row),
              let title = v.viewWithTag(1) as? NSTextField,
              let body = v.viewWithTag(2) as? NSTextField,
              let meta = v.viewWithTag(3) as? NSTextField,
              let age = v.viewWithTag(4) as? NSTextField else { return }
        let n = vm.notifications[row]
        func findTileBtn(_ view: NSView) -> NSButton? {
            if view.identifier?.rawValue == "notifTileBtn", let b = view as? NSButton { return b }
            for s in view.subviews { if let b = findTileBtn(s) { return b } }
            return nil
        }
        if let btn = findTileBtn(v) {
            btn.tag = row
            let ttl = (n.title ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            btn.setAccessibilityLabel(ttl.isEmpty ? "Notification \(row + 1)" : ttl)
        }
        title.stringValue = n.title ?? ""
        let bodyText = n.body ?? ""
        if bodyText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
            body.attributedStringValue = NSAttributedString(string: "")
        } else {
            body.attributedStringValue = attributedCommentBodyCached(bodyText)
        }
        var metaParts: [String] = []
        if let u = n.prURL, !u.isEmpty { metaParts.append(notifPRRef(u)) }
        if let feat = n.feature, !feat.isEmpty { metaParts.append(feat) }
        if let ev = n.event, !ev.isEmpty { metaParts.append(ev) }
        if let sc = n.scope, !sc.isEmpty { metaParts.append(sc) }
        meta.stringValue = metaParts.joined(separator: " · ")
        var ageText = ""
        if let ts = n.timestamp {
            let f = DateFormatter()
            f.locale = Locale(identifier: "en_US_POSIX")
            f.dateFormat = "dd MMM HH:mm"
            if let d = parseISO(ts) { ageText = f.string(from: d) }
            let ageStr = ageString(ts)
            ageText += ageText.isEmpty ? ageStr : " · \(ageStr)"
        }
        age.stringValue = ageText
    }

    func notifPRRef(_ urlString: String) -> String {
        guard let u = URL(string: urlString) else { return urlString }
        let comps = u.pathComponents.filter { $0 != "/" }
        if comps.count >= 4, Int(comps[comps.count - 1]) != nil {
            return "\(comps[1])#\(comps[comps.count - 1])"
        }
        return urlString
    }

    func openNotification(at row: Int) {
        guard row >= 0, row < vm.notifications.count else { return }
        let n = vm.notifications[row]
        closeNotificationsPopover()
        guard let urlString = n.prURL, !urlString.isEmpty else {
            vm.notice = "no PR to open for this notification"
            vm.fire()
            return
        }
        if let pr = vm.features.flatMap(\.allPRs).first(where: { $0.url == urlString }) {
            vm.selectedFeature = pr.feature.isEmpty ? nil : pr.feature
            vm.selectPR(pr)
            openDetailPane()
        } else if let u = URL(string: urlString) {
            NSWorkspace.shared.open(u)
            vm.notice = "opened \(notifPRRef(urlString)) in browser"
            vm.fire()
        }
    }

    // MARK: - Refresh UI

    func refreshUI() {
        let listSig = vm.features.map { "\($0.name)|\($0.openCount ?? -1)|\($0.prCount ?? -1)|\($0.worstStatus ?? "")" }.joined(separator: ";")
            + "#" + vm.filteredPRs.map { "\($0.url)|\($0.title)|\($0.status)|\($0.ciCategory ?? "")|\($0.stack ?? -1)|\($0.stackBlocked == true)|\($0.blockedBy ?? -1)|\($0.unresolvedCount ?? -1)|\($0.selfReviewedAt != nil)|\($0.teamAskedAt != nil)|\($0.snoozed == true)|\($0.waitingSince ?? "")|\(($0.reviewers ?? []).joined(separator: ","))" }.joined(separator: ";")
        if listSig != prListSig {
            prListSig = listSig
            sidebarTable.reloadData()
            prTable.reloadData()
        }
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

        if bellButton != nil {
            let n = vm.notifications.count
            bellButton.title = "\(n)"
            let a11y = "Notifications (\(n) in last \(vm.notificationsDays) days)"
            bellButton.setAccessibilityLabel(a11y)
            bellButton.toolTip = a11y
        }
        if drawerView != nil, !drawerView.isHidden { refreshNotifContent() }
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
        if tableView === notifTable { return vm.notifications.count }
        if tableView === diffTable { return diffLines.count }
        if tableView === commentsTable { return vm.selectedPR == nil ? 0 : (vm.comments?.items?.count ?? 0) }
        return tableView === sidebarTable ? vm.features.count + 1 : vm.filteredPRs.count
    }

    func tableView(_ tableView: NSTableView, heightOfRow row: Int) -> CGFloat {
        if tableView === notifTable {
            // Column width, not bounds: bounds can be pre-layout
            // window width, which under-estimates wrap height and
            // clips titles in short rows.
            let cw = tableView.tableColumns.first?.width ?? 0
            return notifRowHeight(row, width: cw > 0 ? cw : tableView.bounds.width)
        }
        if tableView === commentsTable {
            let cw = tableView.tableColumns.first?.width ?? 0
            return commentsRowHeight(row, width: cw > 0 ? cw : tableView.bounds.width)
        }
        return tableView.rowHeight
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
        if tableView === diffTable {
            let id = NSUserInterfaceItemIdentifier("diffCell")
            var v = tableView.makeView(withIdentifier: id, owner: self) as? NSView
            if v == nil {
                let holder = NSView()
                holder.identifier = id
                let l = label("", size: 12)
                l.tag = 1
                l.font = .monospacedSystemFont(ofSize: 12, weight: .regular)
                l.maximumNumberOfLines = 1
                l.lineBreakMode = .byTruncatingTail
                l.drawsBackground = true
                holder.addSubview(l)
                l.pinToSuperview(insets: NSEdgeInsets(top: 1, left: 10, bottom: 1, right: 0))
                v = holder
            }
            guard let cell = v else { return nil }
            configureDiffCell(cell, row: row)
            return cell
        }
        if tableView === commentsTable {
            guard let items = vm.comments?.items, items.indices.contains(row) else { return nil }
            let id = NSUserInterfaceItemIdentifier("commentCell")
            var v = tableView.makeView(withIdentifier: id, owner: self) as? NSView
            if v == nil {
                v = NSView()
                v?.identifier = id
            }
            guard let holder = v else { return nil }
            for s in holder.subviews { s.removeFromSuperview() }
            let card = commentCard(items[row])
            holder.addSubview(card)
            card.pinToSuperview(insets: NSEdgeInsets(top: 5, left: 8, bottom: 5, right: 8))
            return holder
        }
        if tableView === notifTable {
            let id = NSUserInterfaceItemIdentifier("notifTile")
            var v = tableView.makeView(withIdentifier: id, owner: self) as? NSView
            if v == nil { v = makeNotifTileCell(id) }
            guard let v else { return nil }
            configureNotifTileCell(v, row: row)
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
        if tv === notifTable || tv === commentsTable || tv === diffTable { return } // notif mouseDown opens; comments/diff selection inert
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

// Notification tile table: single click opens (mouseDown), Enter
// opens the keyboard-selected row, Esc closes (local monitor in
// notificationsClicked). Arrow keys move selection natively.
final class NotifTableView: NSTableView {
    weak var notifHandler: MainController?

    override func mouseDown(with event: NSEvent) {
        super.mouseDown(with: event)
        guard let handler = notifHandler else { return }
        let pt = convert(event.locationInWindow, from: nil)
        let row = row(at: pt)
        if row >= 0 { handler.openNotification(at: row) }
    }

    override func keyDown(with event: NSEvent) {
        if event.keyCode == 53 {
            notifHandler?.closeNotificationsPopover()
            return
        }
        if event.keyCode == 36 || event.keyCode == 76 {
            let row = selectedRow
            if row >= 0 { notifHandler?.openNotification(at: row); return }
        }
        super.keyDown(with: event)
    }
}

extension Array {
    subscript(safe index: Int) -> Element? {
        indices.contains(index) ? self[index] : nil
    }
}
