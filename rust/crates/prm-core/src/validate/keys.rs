//! Keybinding keys: normalisation and the reserved set (SPEC section 9.4, Go `config/keybindings.go`).

/// Built-in keys that config may not rebind. Single characters are case-sensitive.
const RESERVED: &[&str] = &[
    "j", "k", "h", "l", "q", "?", "/", "o", "v", "d", "r", "a", "c", "m", "S", "T", "z", "n", "p",
    "f", "x", "A", "[", "]", "D", "L", ".", "J", "K", "u", "N", "up", "down", "left", "right",
    "enter", "space", "esc", "ctrl+s", "ctrl+c",
];

pub fn is_reserved(normalised: &str) -> bool {
    RESERVED.contains(&normalised)
}

/// The normalised form of a config key: printable ASCII as is (a space becomes
/// `space`), `ctrl+<letter>` and `f1`-`f12` in lower case. Anything else is an error.
pub fn normalize(key: &str) -> Result<String, String> {
    let mut chars = key.chars();
    if let (Some(c), None) = (chars.next(), chars.next()) {
        if !(' '..='~').contains(&c) {
            return Err(format!(
                "invalid keybinding {}: a single-character key must be printable ASCII",
                crate::hooks::render::go_quote(key)
            ));
        }
        return Ok(if key == " " {
            "space".into()
        } else {
            key.into()
        });
    }
    let lower = key.to_ascii_lowercase();
    if let Some(rest) = lower.strip_prefix("ctrl+") {
        if rest.len() == 1 && rest.bytes().all(|b| b.is_ascii_lowercase()) {
            return Ok(lower);
        }
        return Err(format!(
            "invalid keybinding {}: ctrl combinations must have the form ctrl+<letter>",
            crate::hooks::render::go_quote(key)
        ));
    }
    if let Some(num) = lower.strip_prefix('f')
        && let Ok(n) = num.parse::<u32>()
        && (1..=12).contains(&n)
        && n.to_string() == num
    {
        return Ok(lower);
    }
    Err(format!(
        "invalid keybinding {}: use a single printable ASCII character, f1-f12, or ctrl+<letter>",
        crate::hooks::render::go_quote(key)
    ))
}
