//! Key naming, config keybinding matching and the marquee clock. Names and
//! normalisation follow Go's `config.NormalizeKeybinding` and bubbletea's
//! `KeyMsg.String()`, so a config key matches the key the user presses.

use super::{App, Screen, style::Marquee};
use ratatui::crossterm::event::{KeyCode, KeyModifiers};
use std::time::Instant;

/// Keys a config keybinding may not use (Go `config.ReservedKeybindings`).
/// `g` and `G` are added: the diff and comments screens use them.
pub(super) const RESERVED: &[&str] = &[
    "j", "k", "h", "l", "q", "?", "/", "o", "v", "d", "r", "a", "c", "m", "S", "T", "z", "n", "p",
    "f", "x", "A", "[", "]", "D", "L", ".", "J", "K", "u", "N", "up", "down", "left", "right",
    "enter", "space", "esc", "ctrl+s", "ctrl+c", "g", "G",
];

/// Normalises one config key (Go `config.NormalizeKeybinding`): one printable
/// ASCII character (case kept, space becomes `space`), `f1`-`f12`, or `ctrl+<letter>`.
pub(super) fn normalize_binding(key: &str) -> Result<String, String> {
    let mut chars = key.chars();
    if let (Some(c), None) = (chars.next(), chars.next()) {
        if !(' '..='~').contains(&c) {
            return Err(format!(
                "invalid keybinding {key:?}: a single-character key must be printable ASCII"
            ));
        }
        return Ok(if c == ' ' {
            "space".into()
        } else {
            c.to_string()
        });
    }
    let lower = key.to_lowercase();
    if let Some(rest) = lower.strip_prefix("ctrl+") {
        if rest.len() == 1 && rest.as_bytes()[0].is_ascii_lowercase() {
            return Ok(lower);
        }
        return Err(format!(
            "invalid keybinding {key:?}: ctrl combinations must have the form ctrl+<letter>"
        ));
    }
    if let Some(num) = lower.strip_prefix('f')
        && let Ok(n) = num.parse::<u8>()
        && (1..=12).contains(&n)
        && n.to_string() == num
    {
        return Ok(lower);
    }
    Err(format!(
        "invalid keybinding {key:?}: use a single printable ASCII character, f1-f12, or ctrl+<letter>"
    ))
}

/// `normalize_binding`, then the reserved-key check. Returns the normalised key.
pub(super) fn check_binding(key: &str) -> Result<String, String> {
    let norm = normalize_binding(key)?;
    if RESERVED.contains(&norm.as_str()) {
        return Err(format!(
            "keybinding {key:?} is reserved: built-in keys cannot be rebound"
        ));
    }
    Ok(norm)
}

impl App {
    /// The name a key press has in config keybindings, or `None` when no
    /// config key can name it (non-character keys, Alt chords).
    pub(super) fn key_name(code: KeyCode, mods: KeyModifiers) -> Option<String> {
        if mods.contains(KeyModifiers::ALT) {
            return None;
        }
        let base = match code {
            KeyCode::Char(c) => c.to_string(),
            KeyCode::F(n) => format!("f{n}"),
            _ => return None,
        };
        if !mods.contains(KeyModifiers::CONTROL) {
            return Some(if base == " " { "space".into() } else { base });
        }
        let mut chars = base.chars();
        match (chars.next(), chars.next()) {
            (Some(c), None) if c.is_ascii_alphabetic() => {
                Some(format!("ctrl+{}", c.to_ascii_lowercase()))
            }
            _ => None,
        }
    }

    /// The command bound to `name`. The config is read on first use. An
    /// invalid config sets a notice and binds nothing.
    pub(super) fn matched_binding(&mut self, name: &str) -> Option<String> {
        if self.keybindings.is_none() {
            let loaded = match self.fetcher.as_ref() {
                Some(c) => c.keybindings(),
                None => Ok(Vec::new()),
            };
            if let Err(e) = &loaded {
                self.notice = Some(format!("config keybindings invalid: {e}"));
            }
            self.keybindings = Some(loaded.unwrap_or_default());
        }
        self.keybindings
            .as_ref()
            .and_then(|kb| kb.iter().find(|(k, _)| k == name).map(|(_, c)| c.clone()))
    }

    /// The marquee clock for a frame. The clock restarts when the focus moves
    /// (tab, screen depth or selected line), so a new item starts at its head.
    pub(super) fn marquee_for(&mut self, at: Instant) -> Marquee {
        let focus = self.focus_id();
        if focus != self.marquee_focus {
            self.marquee_focus = focus;
            self.marquee_start = at;
        }
        Marquee::new(at.saturating_duration_since(self.marquee_start))
    }

    /// Identifies the focused line: the tab or screen, and the selection in it.
    fn focus_id(&self) -> String {
        let at = self.cursors[self.tab].position(&self.home_keys());
        match self.stack.last() {
            None => format!("{}\n{at}", self.tab),
            Some(Screen::Feature { name, cursor }) => {
                format!("f{name}\n{}", cursor.position(&self.feature_keys(name)))
            }
            Some(Screen::Pr(pr)) => format!("p{}\n{}", pr.url, pr.tab as u8),
        }
    }

    /// True when the last frame drew an overflowing marquee and no modal is open:
    /// the loop then redraws on each marquee step.
    pub fn animating(&self) -> bool {
        self.marquee_live && self.overlay.is_none()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn key_names_match_go_keystrings() {
        let none = KeyModifiers::NONE;
        let ctrl = KeyModifiers::CONTROL;
        assert_eq!(App::key_name(KeyCode::Char('A'), none).unwrap(), "A");
        assert_eq!(App::key_name(KeyCode::Char('s'), none).unwrap(), "s");
        assert_eq!(App::key_name(KeyCode::Char('!'), none).unwrap(), "!");
        assert_eq!(App::key_name(KeyCode::Char(' '), none).unwrap(), "space");
        assert_eq!(App::key_name(KeyCode::F(5), none).unwrap(), "f5");
        assert_eq!(App::key_name(KeyCode::Char('x'), ctrl).unwrap(), "ctrl+x");
        assert!(App::key_name(KeyCode::Char('x'), KeyModifiers::ALT).is_none());
        assert!(App::key_name(KeyCode::Enter, none).is_none());
    }

    #[test]
    fn config_keys_normalise_like_go() {
        assert_eq!(normalize_binding("F5").unwrap(), "f5");
        assert_eq!(normalize_binding("ctrl+X").unwrap(), "ctrl+x");
        assert_eq!(normalize_binding(" ").unwrap(), "space");
        assert_eq!(normalize_binding("A").unwrap(), "A");
        assert!(normalize_binding("f05").is_err());
        assert!(normalize_binding("f13").is_err());
        assert!(normalize_binding("ctrl+1").is_err());
        assert!(normalize_binding("é").is_err());
        assert!(check_binding("N").unwrap_err().contains("reserved"));
        assert!(check_binding("n").is_err());
    }
}
