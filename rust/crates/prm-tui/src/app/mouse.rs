//! Hit-testing against what the last frame drew. Every click ends up as the key it stands for.

use super::{App, Screen};
use ratatui::crossterm::event::{KeyCode, KeyModifiers, MouseButton, MouseEvent, MouseEventKind};
use std::ops::Range;
use unicode_width::UnicodeWidthStr;

/// Where the clickable things of the last frame are.
#[derive(Default)]
pub struct Hits {
    pub header: usize,
    pub tabs: Vec<Range<usize>>,
    /// First screen row of the body, and the entry under each body row.
    pub body: usize,
    pub rows: Vec<Option<usize>>,
    pub width: usize,
    pub search: Option<(usize, Option<Range<usize>>)>,
    /// Row of the footer, and the hints drawn on it.
    pub footer: Option<(usize, String)>,
}

#[derive(Default)]
pub struct Outcome {
    pub quit: bool,
    pub redraw: bool,
}

impl App {
    pub fn mouse(&mut self, event: MouseEvent) -> Outcome {
        let (x, y) = (event.column as usize, event.row as usize);
        let down = match event.kind {
            MouseEventKind::ScrollDown => true,
            MouseEventKind::ScrollUp => false,
            MouseEventKind::Down(MouseButton::Left) => {
                return Outcome {
                    quit: self.click(x, y),
                    redraw: true,
                };
            }
            _ => return Outcome::default(),
        };
        self.notice = None;
        // The open overlay takes the wheel; the screen behind it does not move.
        if self.overlay.is_some() {
            self.key(if down { KeyCode::Down } else { KeyCode::Up });
            return Outcome {
                quit: false,
                redraw: true,
            };
        }
        let is_pr = matches!(self.stack.last(), Some(Screen::Pr(_)));
        if is_pr {
            self.pr_wheel(down);
            return Outcome {
                quit: false,
                redraw: true,
            };
        }
        match self.stack.last_mut() {
            Some(Screen::Pr(_)) => unreachable!("handled above"),
            // Lists scroll by their selection. Not through `key`: the wheel is never search text.
            Some(Screen::Feature { .. }) => {
                self.key(if down { KeyCode::Down } else { KeyCode::Up });
            }
            None => {
                let keys = self.home_keys();
                let code = if down { KeyCode::Down } else { KeyCode::Up };
                self.cursors[self.tab].step(&keys, code);
            }
        }
        Outcome {
            quit: false,
            redraw: true,
        }
    }

    fn click(&mut self, x: usize, y: usize) -> bool {
        self.notice = None;
        if x >= self.hits.width {
            return false;
        }
        if let Some((line, help)) = self.hits.footer.clone()
            && y == line
        {
            return hint_at(&help, x).is_some_and(|(code, mods)| self.key_mods(code, mods));
        }
        // The modal covers the body: only its footer answers a click.
        if self.overlay.is_some() {
            return false;
        }
        if let Some((line, clear)) = self.hits.search.clone()
            && y == line
        {
            let search = &mut self.search[self.tab];
            if clear.is_some_and(|c| c.contains(&x)) {
                search.clear();
            } else {
                search.editing = true;
            }
            return false;
        }
        if self.stack.is_empty() {
            self.search[self.tab].editing = false;
        }
        if y == self.hits.header
            && let Some(tab) = self.hits.tabs.iter().position(|t| t.contains(&x))
        {
            self.tab = tab;
            return false;
        }
        let row = y.checked_sub(self.hits.body);
        let Some(&Some(entry)) = row.and_then(|r| self.hits.rows.get(r)) else {
            return false;
        };
        let keys = match self.stack.last() {
            None => self.home_keys(),
            Some(Screen::Feature { name, .. }) => self.feature_keys(name),
            Some(Screen::Pr(_)) => return false,
        };
        let cursor = match self.stack.last_mut() {
            Some(Screen::Feature { cursor, .. }) => cursor,
            _ => &mut self.cursors[self.tab],
        };
        if cursor.position(&keys) == entry {
            return self.key(KeyCode::Enter);
        }
        cursor.select(&keys, entry);
        false
    }
}

/// The key and modifiers behind column `x` of a footer line. In `a/b label`, `a/` is a and the rest is b.
fn hint_at(help: &str, x: usize) -> Option<(KeyCode, KeyModifiers)> {
    let mut at = 0;
    for part in help.split("    ") {
        let end = at + part.width();
        let hint = part.trim_start();
        let start = end - hint.width();
        if (start..end).contains(&x) {
            let second = x - start > 1;
            let word = hint.split(' ').next()?;
            let plain = |code| Some((code, KeyModifiers::NONE));
            return match word {
                "j/k" => plain(KeyCode::Char(if second { 'k' } else { 'j' })),
                "g/G" => plain(KeyCode::Char(if second { 'G' } else { 'g' })),
                "enter" => plain(KeyCode::Enter),
                "esc" => plain(KeyCode::Esc),
                "tab" => plain(KeyCode::Tab),
                "space" => plain(KeyCode::Char(' ')),
                "ctrl+k" => Some((KeyCode::Char('k'), KeyModifiers::CONTROL)),
                "ctrl+s" => Some((KeyCode::Char('s'), KeyModifiers::CONTROL)),
                w if w.chars().count() == 1 => plain(KeyCode::Char(w.chars().next()?)),
                _ => None,
            };
        }
        at = end + 4;
    }
    None
}
