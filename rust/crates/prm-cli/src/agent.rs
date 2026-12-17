//! `agent setup`: installs the pr-manager block into AGENTS.md between markers (Go `agent_cmd.go`).

use crate::agent_block::BLOCK_CORE;
use crate::cli::Ctx;
use crate::flags::{self, Spec};
use crate::fsutil;
use serde::Serialize;
use std::path::Path;

const START: &str = "<!-- pr-manager:agent-setup:start -->";
const END: &str = "<!-- pr-manager:agent-setup:end -->";

const AGENT_USAGE: &str = "Usage: pr-manager agent <setup> [options]

Commands:
  setup [--file <path>] [--dry-run] [--json]   Install the pr-manager agent-setup block into ./AGENTS.md (or --file)
";

const SETUP_USAGE: &str = "Usage: pr-manager agent setup [--file <path>] [--dry-run] [--json]

Install the short pr-manager agent-setup block (between the
<!-- pr-manager:agent-setup:start --> / <!-- pr-manager:agent-setup:end -->
markers) into ./AGENTS.md, creating the file if needed, appending if no
block exists, or replacing the existing block in place. Re-running with an
identical block reports unchanged and rewrites nothing. --dry-run writes
nothing and prints the target path, action, and block. Malformed markers
(start without end, or end before start) are an error and leave the file
untouched.
";

#[derive(Serialize)]
struct SetupData {
    file: String,
    action: String,
    dry_run: bool,
    #[serde(skip_serializing_if = "String::is_empty")]
    block: String,
}

/// Go `planAgentSetup`: (new content, dry-run action, action). Malformed markers are an error.
fn plan(content: Option<&str>) -> Result<(String, &'static str, &'static str), String> {
    let Some(content) = content else {
        return Ok((format!("{BLOCK_CORE}\n"), "create", "created"));
    };
    let start = content.find(START);
    let end = content.find(END);
    let (start, end) = match (start, end) {
        (None, None) => {
            let sep = if content.ends_with("\n\n") {
                ""
            } else if content.ends_with('\n') {
                "\n"
            } else {
                "\n\n"
            };
            return Ok((
                format!("{content}{sep}{BLOCK_CORE}\n"),
                "append",
                "appended",
            ));
        }
        (Some(s), Some(e)) if e >= s => (s, e),
        _ => return Err(malformed("start/end markers missing or out of order")),
    };
    let end_of_block = end + END.len();
    if content[start + START.len()..end].contains(START) {
        return Err(malformed("duplicate start marker"));
    }
    if content[start..end_of_block] == *BLOCK_CORE {
        return Ok((content.to_string(), "update", "unchanged"));
    }
    let replaced = format!(
        "{}{BLOCK_CORE}{}",
        &content[..start],
        &content[end_of_block..]
    );
    Ok((replaced, "update", "updated"))
}

fn malformed(detail: &str) -> String {
    format!("malformed pr-manager agent-setup markers ({detail})")
}

/// `agent [setup ...]`
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager agent: missing subcommand (setup)".into(),
            "Run 'pr-manager agent --help' for usage",
        );
    };
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{AGENT_USAGE}");
            0
        }
        "setup" => setup(ctx, &args[1..]),
        other => ctx.usage(
            format!("pr-manager agent: unknown subcommand {other:?}"),
            "Run 'pr-manager agent --help' for usage",
        ),
    }
}

fn setup(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!("{SETUP_USAGE}");
        return 0;
    }
    let spec = Spec {
        values: &[("file", false)],
        bools: &["dry-run"],
    };
    let parsed = match flags::parse(args, &spec) {
        Ok(p) => p,
        Err(e) => {
            return ctx.usage(
                format!("pr-manager agent setup: {e}"),
                "Run 'pr-manager agent setup --help' for usage",
            );
        }
    };
    if let Some(extra) = parsed.positional.first() {
        return ctx.usage(
            format!("pr-manager agent setup: unexpected argument {extra:?}"),
            "Run 'pr-manager agent setup --help' for usage",
        );
    }
    let cwd = match std::env::current_dir() {
        Ok(d) => d,
        Err(e) => return ctx.usage(format!("pr-manager agent setup: {e}"), ""),
    };
    let file = match parsed.single("file") {
        "" => fsutil::clean(&cwd.join("AGENTS.md")),
        raw => fsutil::under_cwd(&cwd, raw),
    };
    let file_text = file.display().to_string();
    let dry_run = parsed.flag("dry-run");

    let existing = match std::fs::read_to_string(&file) {
        Ok(text) => Some(text),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => None,
        Err(e) => {
            return ctx.fail(
                "agent_setup_failed",
                format!("pr-manager agent setup: {e}"),
                "",
                2,
            );
        }
    };
    let (new_content, dry_action, normal_action) = match plan(existing.as_deref()) {
        Ok(v) => v,
        Err(msg) => {
            return ctx.fail(
                "invalid_agent_setup",
                msg,
                "Fix the <!-- pr-manager:agent-setup:start --> / <!-- pr-manager:agent-setup:end --> markers in the file, or remove the broken block; the file was left untouched",
                2,
            );
        }
    };
    let block = format!("{BLOCK_CORE}\n");

    if dry_run {
        let data = SetupData {
            file: file_text.clone(),
            action: dry_action.into(),
            dry_run: true,
            block: block.clone(),
        };
        // `block` ends in a newline, and the text line adds one more, as Go prints it.
        return ctx.success(
            &data,
            &[],
            &[format!("{dry_action}: {file_text}"), BLOCK_CORE.into()],
        );
    }

    let unchanged = existing.as_deref() == Some(new_content.as_str());
    if !unchanged {
        if let Some(dir) = file
            .parent()
            .filter(|d| !d.as_os_str().is_empty() && *d != Path::new("."))
            && let Err(e) = std::fs::create_dir_all(dir)
        {
            return ctx.fail(
                "agent_setup_failed",
                format!("pr-manager agent setup: {e}"),
                "",
                2,
            );
        }
        if let Err(e) = std::fs::write(&file, new_content.as_bytes()) {
            return ctx.fail(
                "agent_setup_failed",
                format!("pr-manager agent setup: {e}"),
                "",
                2,
            );
        }
    }
    let action = if unchanged {
        "unchanged"
    } else {
        normal_action
    };
    let data = SetupData {
        file: file_text.clone(),
        action: action.into(),
        dry_run: false,
        block: String::new(),
    };
    ctx.success(&data, &[], &[format!("{action}: {file_text}")])
}
