//! Off-thread fetching for the PR screen: spawn, sequence numbers, and
//! applying results (or discarding stale ones).

use super::client::Client;
use super::overlay::Overlay;
use super::pr::{FetchMsg, Load, PrTab, cap_diff};
use super::{App, Screen, md::strip_escapes, style::*};
use std::sync::Arc;

impl App {
    pub fn set_fetcher(&mut self, fetcher: Arc<dyn Client>) {
        self.fetcher = Some(fetcher);
    }

    pub fn pending_fetch(&self) -> bool {
        self.in_flight > 0
    }

    pub(super) fn next_seq(&mut self) -> u64 {
        self.seq_counter += 1;
        self.seq_counter
    }

    /// Drain finished fetches. Returns true when a result was applied.
    pub fn pump(&mut self) -> bool {
        let mut changed = false;
        let mut refresh: Vec<String> = Vec::new();
        while let Ok(msg) = self.rx.try_recv() {
            self.in_flight = self.in_flight.saturating_sub(1);
            let (applied, sent) = self.apply(msg);
            changed |= applied;
            if let Some(url) = sent {
                refresh.push(url);
            }
        }
        for url in refresh {
            self.start_comments(&url);
        }
        changed
    }

    /// Applies one result if it still belongs to the open PR screen.
    /// The `Some(url)` case is a successful send: refresh the timeline.
    fn apply(&mut self, msg: FetchMsg) -> (bool, Option<String>) {
        // Dialog results apply to the open overlay, not the PR screen.
        let msg = match msg {
            FetchMsg::Preflight { seq, url, result } => {
                return (self.apply_preflight(seq, &url, result), None);
            }
            FetchMsg::Action { seq, result } => return (self.apply_action(seq, result), None),
            msg => msg,
        };
        let Some(Screen::Pr(pr)) = self.stack.last_mut() else {
            return (false, None);
        };
        match msg {
            FetchMsg::Preflight { .. } | FetchMsg::Action { .. } => (false, None),
            FetchMsg::Diff { seq, url, result } => {
                if url != pr.url || seq != pr.diff.seq {
                    return (false, None);
                }
                pr.diff.load = match result {
                    Ok(d) => Load::Ready(cap_diff(d)),
                    Err(e) => Load::Failed(one_line(&strip_escapes(&e))),
                };
                (true, None)
            }
            FetchMsg::Comments { seq, url, result } => {
                if url != pr.url || seq != pr.comments.seq {
                    return (false, None);
                }
                pr.comments.load = match result {
                    Ok(mut v) => {
                        for it in &mut v.items {
                            it.author = strip_escapes(&it.author);
                            it.body = strip_escapes(&it.body);
                            it.path = strip_escapes(&it.path);
                            for r in &mut it.replies {
                                r.author = strip_escapes(&r.author);
                                r.body = strip_escapes(&r.body);
                            }
                        }
                        pr.comments.cache = None;
                        Load::Ready(v)
                    }
                    Err(e) => Load::Failed(one_line(&strip_escapes(&e))),
                };
                (true, None)
            }
            FetchMsg::Sent { seq, url, result } => {
                if url != pr.url || seq != pr.comments.send_seq {
                    return (false, None);
                }
                match result {
                    Ok(()) => {
                        pr.comments.draft.clear();
                        pr.comments.target = None;
                        pr.comments.err = None;
                        pr.comments.selected = None;
                        pr.comments.reveal = true;
                        (true, Some(url))
                    }
                    Err(e) => {
                        // The typed text stays.
                        pr.comments.err = Some(one_line(&strip_escapes(&e)));
                        (true, None)
                    }
                }
            }
        }
    }

    /// Stores a merge preflight, if the merge dialog that asked is still open.
    fn apply_preflight(
        &mut self,
        seq: u64,
        url: &str,
        result: Result<Box<prm_core::MergePreflight>, String>,
    ) -> bool {
        match self.overlay.as_mut() {
            Some(Overlay::Merge(m)) if m.seq == seq && m.url == url => {
                m.pf = Some(result.map(|p| *p));
                true
            }
            _ => false,
        }
    }

    /// Applies a finished action. A dialog submit closes its dialog on success;
    /// on failure a composer keeps its text and shows the error.
    pub(super) fn apply_action(&mut self, seq: u64, result: Result<String, String>) -> bool {
        let composer = matches!(&self.overlay, Some(Overlay::Composer(c)) if c.busy == Some(seq));
        let merge = matches!(&self.overlay, Some(Overlay::Merge(m)) if m.busy == Some(seq));
        match result {
            Ok(msg) => {
                if composer || merge {
                    self.overlay = None;
                }
                self.notice = Some(msg);
                self.reload(self.now);
            }
            Err(e) => match self.overlay.as_mut() {
                Some(Overlay::Composer(c)) if composer => {
                    c.busy = None;
                    c.err = Some(e);
                }
                _ => {
                    if merge {
                        self.overlay = None;
                    }
                    self.notice = Some(e);
                }
            },
        }
        true
    }

    pub(super) fn spawn<T: Send + 'static>(
        &mut self,
        work: impl FnOnce(Arc<dyn Client>) -> T + Send + 'static,
        done: impl FnOnce(T) -> FetchMsg + Send + 'static,
    ) {
        let Some(fetcher) = self.fetcher.clone() else {
            return;
        };
        let tx = self.tx.clone();
        self.in_flight += 1;
        std::thread::spawn(move || {
            let _ = tx.send(done(work(fetcher)));
        });
    }

    pub(super) fn start_diff(&mut self, url: &str) -> u64 {
        if self.fetcher.is_none() {
            if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
                pr.diff.load = Load::Failed("no GitHub client is configured".into());
            }
            return 0;
        }
        let seq = self.next_seq();
        if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
            pr.diff.seq = seq;
            pr.diff.load = Load::Loading;
            pr.diff.scroll = 0;
        }
        let url = url.to_string();
        let tag = url.clone();
        self.spawn(
            move |f| f.diff(&url),
            move |result| FetchMsg::Diff {
                seq,
                url: tag,
                result,
            },
        );
        seq
    }

    pub(super) fn start_comments(&mut self, url: &str) -> u64 {
        if self.fetcher.is_none() {
            if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
                pr.comments.load = Load::Failed("no GitHub client is configured".into());
            }
            return 0;
        }
        let seq = self.next_seq();
        if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
            pr.comments.seq = seq;
            pr.comments.load = Load::Loading;
        }
        let url = url.to_string();
        let tag = url.clone();
        self.spawn(
            move |f| f.comments(&url),
            move |result| FetchMsg::Comments {
                seq,
                url: tag,
                result,
            },
        );
        seq
    }

    /// Starts the fetch for a tab the first time it is shown. With no
    /// fetcher configured the tab shows the error instead of fetching.
    pub(super) fn ensure_tab_fetch(&mut self) {
        let Some(Screen::Pr(pr)) = self.stack.last() else {
            return;
        };
        let (tab, url, needs_diff, needs_comments) = (
            pr.tab,
            pr.url.clone(),
            matches!(pr.diff.load, Load::Idle),
            matches!(pr.comments.load, Load::Idle),
        );
        if tab == PrTab::Diff && needs_diff {
            if self.fetcher.is_none() {
                if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
                    pr.diff.load = Load::Failed("no GitHub client is configured".into());
                }
            } else {
                self.start_diff(&url);
            }
        }
        if tab == PrTab::Comments && needs_comments {
            if self.fetcher.is_none() {
                if let Some(Screen::Pr(pr)) = self.stack.last_mut() {
                    pr.comments.load = Load::Failed("no GitHub client is configured".into());
                }
            } else {
                self.start_comments(&url);
            }
        }
    }
}
