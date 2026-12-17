//! Builds hook, schedule and action inputs from parsed flags (Go: `hooks_mutation_cmd.go`,
//! `schedules_mutation_cmd.go`, `actions_cmd.go`). Errors are (message, hint) pairs.

use crate::flags::Parsed;
use prm_core::{HookInput, HookSpec, ScheduleActionSpec, ScheduleInput, ScheduleSpec};

pub type CliErr = (String, String);

/// `Run 'pr-manager <cmd> --help' for usage`.
pub fn help_hint(cmd: &str) -> String {
    format!("Run 'pr-manager {cmd} --help' for usage")
}

/// `--timeout`: a present value must parse as an integer (Go `strconv.Atoi`).
pub fn timeout(p: &Parsed, cmd: &str) -> Result<Option<i64>, CliErr> {
    if !p.has("timeout") {
        return Ok(None);
    }
    let raw = p.single("timeout");
    raw.parse::<i64>().map(Some).map_err(|_| {
        (
            format!("pr-manager {cmd}: invalid --timeout {raw:?} (want positive seconds)"),
            help_hint(cmd),
        )
    })
}

/// Action flags into a `HookInput`. Presence of a flag (not its value) selects the kind.
/// Returns the input and whether any action flag was given.
pub fn hook_input(p: &Parsed, cmd: &str, allow_mode: bool) -> Result<(HookInput, bool), CliErr> {
    let has_command = p.has("command");
    let has_body = p.has("notify-body");
    let has_title = p.has("notify-title");
    let has_kind = has_command || has_body || !p.single("notify-title").trim().is_empty();
    let input = HookInput {
        command: has_command.then(|| p.single("command").to_string()),
        notify_body: has_body.then(|| p.single("notify-body").to_string()),
        notify_title: has_title.then(|| p.single("notify-title").to_string()),
        timeout: timeout(p, cmd)?,
        mode: (allow_mode && p.has("mode")).then(|| p.single("mode").to_string()),
    };
    Ok((input, has_kind))
}

/// Schedule fields and the first action (legacy flags), for add-schedule.
pub fn schedule_input(p: &Parsed, cmd: &str) -> Result<(ScheduleInput, bool), CliErr> {
    let (action, has_kind) = hook_input(p, cmd, false)?;
    let input = ScheduleInput {
        cron: p.single("cron").to_string(),
        timezone: p.single("tz").to_string(),
        expiry: p.single("expiry").to_string(),
        mode: p.has("mode").then(|| p.single("mode").to_string()),
        action,
        actions: vec![],
    };
    Ok((input, has_kind))
}

/// Strict JSON: unknown fields are errors (Go `decodeStrictJSON`). The unknown-field
/// message is worded as Go's decoder words it; other decode errors keep serde's text.
pub fn decode_strict<T: serde::de::DeserializeOwned>(raw: &str) -> Result<T, String> {
    serde_json::from_str::<T>(raw).map_err(|e| {
        let msg = e.to_string();
        match msg
            .strip_prefix("unknown field `")
            .and_then(|r| r.split_once('`'))
        {
            Some((field, _)) => format!("json: unknown field {field:?}"),
            None => msg,
        }
    })
}

/// Hint for a bad `--hook`, `--schedule` or `--actions` value (Go `failSpecJSON`).
pub fn spec_json_err(cmd: &str, flag: &str, detail: &str) -> CliErr {
    (
        format!("pr-manager {cmd}: invalid --{flag} JSON: {detail}"),
        format!(
            "Pass one JSON array; field names mirror the tracking.yaml shape — see 'pr-manager {cmd} --help'"
        ),
    )
}

fn is_json_null(raw: &str) -> bool {
    raw.trim() == "null"
}

/// `--hook '[...]'` (strict array), or none when absent.
pub fn hook_specs(p: &Parsed, cmd: &str) -> Result<Option<Vec<HookSpec>>, CliErr> {
    if !p.has("hook") {
        return Ok(None);
    }
    let raw = p.single("hook");
    if is_json_null(raw) {
        return Err(spec_json_err(cmd, "hook", "must be a JSON array, got null"));
    }
    decode_strict::<Vec<HookSpec>>(raw)
        .map(Some)
        .map_err(|e| spec_json_err(cmd, "hook", &e))
}

/// `--schedule '[...]'` (strict array), or none when absent.
pub fn schedule_specs(p: &Parsed, cmd: &str) -> Result<Option<Vec<ScheduleSpec>>, CliErr> {
    if !p.has("schedule") {
        return Ok(None);
    }
    let raw = p.single("schedule");
    if is_json_null(raw) {
        return Err(spec_json_err(
            cmd,
            "schedule",
            "must be a JSON array, got null",
        ));
    }
    decode_strict::<Vec<ScheduleSpec>>(raw)
        .map(Some)
        .map_err(|e| spec_json_err(cmd, "schedule", &e))
}

/// `--actions '[...]'` for add-schedule: alone, at least one item.
pub fn schedule_actions(
    p: &Parsed,
    cmd: &str,
    input: &mut ScheduleInput,
    has_kind: bool,
) -> Result<(), CliErr> {
    if !p.has("actions") {
        return Ok(());
    }
    let raw = p.single("actions");
    if is_json_null(raw) {
        return Err(spec_json_err(
            cmd,
            "actions",
            "must be a JSON array, got null",
        ));
    }
    let legacy = has_kind
        || ["command", "notify-body", "notify-title", "timeout"]
            .iter()
            .any(|f| p.has(f));
    if legacy {
        return Err((
            format!(
                "pr-manager {cmd}: --actions cannot be combined with --command/--notify-body/--notify-title/--timeout"
            ),
            format!(
                "Pass --actions '[...]' alone, or one legacy --command/--notify-body action; see 'pr-manager {cmd} --help'"
            ),
        ));
    }
    let specs = decode_strict::<Vec<ScheduleActionSpec>>(raw)
        .map_err(|e| spec_json_err(cmd, "actions", &e))?;
    if specs.is_empty() {
        return Err((
            format!("pr-manager {cmd}: --actions must contain at least one action"),
            help_hint(cmd),
        ));
    }
    input.actions = specs.into_iter().map(|s| s.input()).collect();
    Ok(())
}

/// Index flag: a 0-based integer when present (Go `hookIndexBad`).
pub fn index(p: &Parsed, cmd: &str) -> Result<Option<i64>, CliErr> {
    if !p.has("index") {
        return Ok(None);
    }
    let raw = p.single("index");
    raw.parse::<i64>().map(Some).map_err(|_| {
        (
            format!("pr-manager {cmd}: invalid --index {raw:?} (want a 0-based integer)"),
            help_hint(cmd),
        )
    })
}

/// Action flags for `add-action`: name, on and the hook-style payload.
pub fn action_input(
    p: &Parsed,
    cmd: &str,
    confirm: bool,
) -> Result<(prm_core::ActionInput, bool), CliErr> {
    let (action, has_kind) = hook_input(p, cmd, false)?;
    Ok((
        prm_core::ActionInput {
            name: p.single("name").to_string(),
            on: p.single("on").to_string(),
            confirm,
            action,
        },
        has_kind,
    ))
}
