//! Output and error plumbing shared by every command (Go: `cli.go`).
//! Success envelopes go to stdout; error envelopes go to stderr (Go `failExit`).

use prm_core::{Service, WriteError};
use serde::Serialize;
use std::io::IsTerminal;
use std::path::PathBuf;

#[derive(Debug, Default, Clone)]
pub struct Globals {
    pub config_dir: Option<PathBuf>,
    pub json: bool,
    pub yes: bool,
    pub override_stack: bool,
}

pub struct Ctx {
    pub globals: Globals,
    pub dir: PathBuf,
}

#[derive(Serialize)]
struct SuccessEnvelope<'a, T: Serialize> {
    schema_version: u8,
    ok: bool,
    data: &'a T,
}

#[derive(Serialize)]
struct ErrorEnvelope<'a> {
    schema_version: u8,
    ok: bool,
    error: ErrorBody<'a>,
}

#[derive(Serialize)]
struct ErrorBody<'a> {
    code: &'a str,
    message: &'a str,
    #[serde(skip_serializing_if = "str::is_empty")]
    hint: &'a str,
}

impl Ctx {
    pub fn new(globals: Globals) -> Ctx {
        let dir = globals
            .config_dir
            .clone()
            .unwrap_or_else(prm_core::default_config_dir);
        Ctx { globals, dir }
    }

    /// The core service. Only the binary sets `gh`; prm-core never starts `gh` by default.
    pub fn service(&self) -> Service {
        let mut svc = Service::new(&self.dir);
        svc.gh = Some(prm_core::Gh::default());
        svc
    }

    pub fn json(&self) -> bool {
        self.globals.json
    }

    /// Confirm prompts run only on a terminal, never in --json mode (Go `isInteractiveMode`).
    pub fn interactive(&self) -> bool {
        !self.globals.json && std::io::stdout().is_terminal() && std::io::stdin().is_terminal()
    }

    /// `--yes` or an answer of y on a terminal. Off a terminal, the answer is no.
    pub fn confirm(&self, prompt: &str) -> bool {
        if self.globals.yes {
            return true;
        }
        if !self.interactive() {
            return false;
        }
        use std::io::{BufRead, Write};
        print!("{prompt} [y/N] ");
        let _ = std::io::stdout().flush();
        let mut line = String::new();
        let _ = std::io::stdin().lock().read_line(&mut line);
        matches!(line.trim().to_lowercase().as_str(), "y" | "yes")
    }

    /// Success: the JSON envelope, or text lines and `warning:` lines.
    pub fn success<T: Serialize>(&self, data: &T, warnings: &[String], lines: &[String]) -> i32 {
        if self.json() {
            let env = SuccessEnvelope {
                schema_version: 1,
                ok: true,
                data,
            };
            println!("{}", go_json(&env));
            return 0;
        }
        for line in lines {
            println!("{line}");
        }
        for w in warnings {
            println!("warning: {w}");
        }
        0
    }

    /// Error: the JSON envelope on stderr, or `error:` and `hint:` lines.
    pub fn fail(&self, code: &str, message: String, hint: &str, exit: i32) -> i32 {
        if self.json() {
            let env = ErrorEnvelope {
                schema_version: 1,
                ok: false,
                error: ErrorBody {
                    code,
                    message: &message,
                    hint,
                },
            };
            eprintln!("{}", go_json(&env));
            return exit;
        }
        eprintln!("error: {message}");
        if !hint.is_empty() {
            eprintln!("hint: {hint}");
        }
        exit
    }

    /// Maps a core error to the envelope (Go `failCore`).
    pub fn fail_core(&self, e: &WriteError) -> i32 {
        if !e.code.is_empty() {
            let hint = if e.hint.is_empty() {
                fallback_hint(&e.code).to_string()
            } else {
                e.hint.clone()
            };
            return self.fail(&e.code, e.message.clone(), &hint, e.exit_code);
        }
        self.fail_message(&e.message)
    }

    /// A store error (no code): the file named in the message picks the code (Go `failCore`).
    pub fn fail_message(&self, message: &str) -> i32 {
        let code = if message.contains("config.yaml") {
            "config_invalid"
        } else if message.contains("tracking.yaml") {
            "tracking_invalid"
        } else {
            "usage_error"
        };
        self.fail(code, message.to_string(), fallback_hint(code), 2)
    }

    pub fn usage(&self, message: String, hint: &str) -> i32 {
        self.fail("usage_error", message, hint, 2)
    }
}

/// Hint for file-invalid codes that arrive without one (Go `fallbackHintForCode`).
/// Serializes one JSON envelope the way Go's encoder does: `<`, `>`, `&` and the
/// U+2028/U+2029 separators inside strings become `\uXXXX` escapes.
fn go_json<T: Serialize>(value: &T) -> String {
    serde_json::to_string(value)
        .unwrap_or_default()
        .replace('<', "\\u003c")
        .replace('>', "\\u003e")
        .replace('&', "\\u0026")
        .replace('\u{2028}', "\\u2028")
        .replace('\u{2029}', "\\u2029")
}

fn fallback_hint(code: &str) -> &'static str {
    match code {
        "tracking_invalid" => "Fix the YAML in tracking.yaml; nothing was written",
        "config_invalid" => {
            "Fix the YAML in config.yaml (run 'pr-manager config validate'); nothing was written"
        }
        _ => "",
    }
}
