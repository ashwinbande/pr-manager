//! The `defaults:` template block (Go `config/validate_defaults.go`): the strict
//! live-global bar. Every item must be PR-shaped, so no `mode:` anywhere.

use super::actions::{self, Ctx, Unknown};
use super::names::{self, SCHEDULE_DUE};
use super::tree::Node;
use super::vars::{self, go_quote};
use super::{Issue, Report};
use std::collections::HashSet;

/// Go `validateDefaults`. `keys` are the effective keys (global, defaults and, when tracking-aware, tracking).
pub fn check(
    report: &mut Report,
    root: &Node,
    tracking: Option<&HashSet<String>>,
    keys: &HashSet<String>,
) {
    let Some(def) = root.field("defaults").filter(|n| !n.is_null()) else {
        return;
    };
    if !def.is_map() {
        report.errors.push(Issue::new(
            "defaults",
            def.line,
            "defaults must be a mapping with hooks/schedules/vars/stamps".into(),
        ));
        return;
    }
    let aware = tracking.is_some();
    {
        let mut ctx = Ctx {
            report: &mut *report,
            tracking: false,
            unknown: Unknown::Global {
                label: "defaults hook",
                defaults: true,
                aware,
            },
            keys,
        };
        hooks(&mut ctx, def);
        schedules(&mut ctx, def);
    }
    vars_block(report, def);
    stamps(report, def);
}

fn hooks(ctx: &mut Ctx<'_>, def: &Node) {
    let Some(map) = def.field("hooks").filter(|n| !n.is_null()) else {
        return;
    };
    if !map.is_map() {
        ctx.err_at(
            "defaults.hooks",
            map,
            "defaults.hooks must be a mapping of event -> list of actions".into(),
        );
        return;
    }
    for (key, list) in map.entries() {
        let event = key.value();
        let event_path = format!("defaults.hooks.{event}");
        if event == SCHEDULE_DUE {
            ctx.err_at(&event_path, key, format!("{SCHEDULE_DUE} is not a hook-bindable event at any scope (defaults hooks use PR shape)"));
        } else if names::is_review_event(event) {
            ctx.err_at(
                &event_path,
                key,
                format!(
                    "{} is global-only (config.yaml hooks); defaults hooks copy onto PR entries",
                    go_quote(event)
                ),
            );
        } else if names::is_feature_event(event) {
            ctx.err_at(&event_path, key, format!("feature event {} cannot be in defaults: defaults hooks are PR-shaped and copy onto PR entries (feature events bind at global/feature scope only)", go_quote(event)));
        } else if !names::is_known_hook_event(event) {
            ctx.err_at(
                &event_path,
                key,
                format!(
                    "unknown hook event {} (known events: {})",
                    go_quote(event),
                    names::known_list()
                ),
            );
        }
        if list.is_null() {
            continue;
        }
        if !list.is_seq() {
            ctx.err_at(
                &event_path,
                list,
                format!(
                    "defaults hooks for event {} must be a list of actions",
                    go_quote(event)
                ),
            );
            continue;
        }
        for (idx, item) in list.items().iter().enumerate() {
            let item_path = format!("{event_path}[{idx}]");
            if !item.is_map() {
                ctx.err_at(
                    &item_path,
                    item,
                    "defaults hook entry must be a mapping with a command or notify".into(),
                );
                continue;
            }
            if item.get("mode").is_some() {
                ctx.err_at(&format!("{item_path}.mode"), item, "mode is not allowed in defaults hooks (defaults use PR shape; there is no defaults scope)".into());
            }
            actions::item(ctx, item, &item_path);
        }
    }
}

fn schedules(ctx: &mut Ctx<'_>, def: &Node) {
    let Some(map) = def.field("schedules").filter(|n| !n.is_null()) else {
        return;
    };
    if !map.is_map() {
        ctx.err_at(
            "defaults.schedules",
            map,
            "defaults.schedules must be a mapping of name -> schedule".into(),
        );
        return;
    }
    for (key, sched) in map.entries() {
        let name = key.value();
        let sched_path = format!("defaults.schedules.{name}");
        if name.trim().is_empty() {
            ctx.err_at(
                &sched_path,
                key,
                "defaults schedule name must not be empty".into(),
            );
            continue;
        }
        if sched.is_null() || !sched.is_map() {
            ctx.err_at(
                &sched_path,
                sched,
                format!(
                    "defaults schedule {} must be a mapping with cron and actions",
                    go_quote(name)
                ),
            );
            continue;
        }
        if sched.get("mode").is_some() {
            ctx.err_at(&format!("{sched_path}.mode"), sched, "mode is not allowed on defaults schedules (defaults use PR shape; schedule_due binds nowhere)".into());
        }
        check_cron(ctx, sched, &sched_path, name);
        check_expiry(ctx, sched, &sched_path);
        check_actions(ctx, sched, &sched_path, name);
    }
}

fn check_cron(ctx: &mut Ctx<'_>, sched: &Node, sched_path: &str, name: &str) {
    let cron = sched.field("cron");
    let tz = sched
        .field("timezone")
        .filter(|t| t.is_scalar())
        .map_or("", |t| t.value());
    match cron {
        Some(c) if !c.is_null() && c.is_scalar() && !c.value().trim().is_empty() => {
            if let Err(e) = crate::service::scan::validate_cron(c.value(), tz) {
                ctx.err_at(
                    &format!("{sched_path}.cron"),
                    c,
                    format!("invalid defaults schedule cron/timezone: {e}"),
                );
            }
        }
        _ => ctx.err_at(
            &format!("{sched_path}.cron"),
            sched,
            format!(
                "defaults schedule {} needs a cron expression",
                go_quote(name)
            ),
        ),
    }
}

fn check_expiry(ctx: &mut Ctx<'_>, sched: &Node, sched_path: &str) {
    let Some(expiry) = sched.field("expiry").filter(|n| !n.is_null()) else {
        return;
    };
    let path = format!("{sched_path}.expiry");
    if !expiry.is_scalar() {
        ctx.err_at(
            &path,
            expiry,
            "defaults schedule expiry must be a duration like 1h".into(),
        );
    } else if go_duration(expiry.value()).is_none_or(|d| d < 0.0) {
        ctx.err_at(
            &path,
            expiry,
            format!(
                "invalid defaults schedule expiry {} (want a duration like 1h, or 0 for no expiry)",
                go_quote(expiry.value())
            ),
        );
    }
}

fn check_actions(ctx: &mut Ctx<'_>, sched: &Node, sched_path: &str, name: &str) {
    let path = format!("{sched_path}.actions");
    let list = match sched.field("actions") {
        Some(l) if !l.is_null() => l,
        _ => {
            ctx.err_at(
                &path,
                sched,
                format!(
                    "defaults schedule {} needs an actions list (>= 1 action)",
                    go_quote(name)
                ),
            );
            return;
        }
    };
    if !list.is_seq() {
        ctx.err_at(
            &path,
            list,
            "defaults schedule actions must be a list".into(),
        );
        return;
    }
    if list.items().is_empty() {
        ctx.err_at(
            &path,
            list,
            format!(
                "defaults schedule {} needs at least one action",
                go_quote(name)
            ),
        );
        return;
    }
    let mut seen = HashSet::new();
    for (idx, item) in list.items().iter().enumerate() {
        let item_path = format!("{path}[{idx}]");
        if !item.is_map() {
            ctx.err_at(
                &item_path,
                item,
                "defaults schedule action must be a mapping with a command or notify".into(),
            );
            continue;
        }
        if item.get("mode").is_some() {
            ctx.err_at(
                &format!("{item_path}.mode"),
                item,
                "mode is not allowed inside defaults schedule actions (no mode in PR shape)".into(),
            );
        }
        actions::item(ctx, item, &item_path);
        // Duplicate identical actions are a copy error too (core validateScheduleInput).
        if let Some(id) = action_identity(item)
            && !seen.insert(id)
        {
            ctx.err_at(
                &item_path,
                item,
                format!("duplicate action in defaults schedule {} actions list (identical kind/payload/timeout)", go_quote(name)),
            );
        }
    }
}

/// Kind, payload and timeout text of one action, or `None` when it has neither kind.
fn action_identity(item: &Node) -> Option<String> {
    let timeout = item
        .field("timeout_seconds")
        .filter(|t| !t.is_null() && t.is_scalar())
        .map_or("", |t| t.value());
    if let Some(cmd) = item
        .field("command")
        .filter(|c| !c.is_null() && c.is_scalar())
    {
        return Some(format!("command\0{}\0{timeout}", cmd.value()));
    }
    let notify = item
        .field("notify")
        .filter(|n| !n.is_null() && n.is_map())?;
    let title = notify
        .field("title")
        .filter(|t| !t.is_null() && t.is_scalar() && !t.value().trim().is_empty())
        .map_or("pr-manager", |t| t.value());
    let body = notify
        .field("body")
        .filter(|b| b.is_scalar())
        .map_or("", |b| b.value());
    Some(format!("notify\0{title}\0{body}\0{timeout}"))
}

fn vars_block(report: &mut Report, def: &Node) {
    let Some(map) = def.field("vars").filter(|n| !n.is_null()) else {
        return;
    };
    if !map.is_map() {
        report.errors.push(Issue::new(
            "defaults.vars",
            map.line,
            "defaults.vars must be a mapping of var keys to values".into(),
        ));
        return;
    }
    let mut dup = Vec::new();
    let list = vars::entries(map, "defaults.vars", Some(&mut dup));
    report.errors.extend(dup);
    vars::check_basics(&list, &mut report.errors, &mut report.warnings);
    let sizes = vars::check_sizes(&list, &mut report.errors);
    vars::check_collisions_and_total(&list, &sizes, "defaults.vars", &mut report.errors);
}

fn stamps(report: &mut Report, def: &Node) {
    let Some(map) = def.field("stamps").filter(|n| !n.is_null()) else {
        return;
    };
    if !map.is_map() {
        report.errors.push(Issue::new(
            "defaults.stamps",
            map.line,
            "defaults.stamps must be a mapping with self_reviewed/snooze".into(),
        ));
        return;
    }
    if let Some((key, value)) = map.get("self_reviewed").filter(|(_, v)| !v.is_null()) {
        let path = "defaults.stamps.self_reviewed";
        if !value.is_scalar() || value.kind_tag() != Some(super::tree::Tag::Bool) {
            report.errors.push(Issue::new(
                path,
                value.line,
                format!(
                    "defaults.stamps.self_reviewed must be true or false, got {}",
                    go_quote(value.value())
                ),
            ));
        } else if value.value() == "true" {
            report.warnings.push(Issue::new(
                path,
                key.line,
                "defaults.stamps.self_reviewed stamps every copied PR self-reviewed at add time: new PRs are reminder-eligible before you look at them and fire self_reviewed on the first poll (issue #11)".into(),
            ));
        }
    }
    if let Some(snooze) = map.field("snooze").filter(|n| !n.is_null()) {
        snooze_check(report, snooze);
    }
}

fn snooze_check(report: &mut Report, snooze: &Node) {
    let path = "defaults.stamps.snooze";
    if !snooze.is_scalar() {
        report.errors.push(Issue::new(
            path,
            snooze.line,
            "defaults.stamps.snooze must be a relative duration string like 24h".into(),
        ));
        return;
    }
    let raw = snooze.value().trim();
    if chrono::DateTime::parse_from_rfc3339(raw).is_ok() {
        report.errors.push(Issue::new(
            path,
            snooze.line,
            "defaults.stamps.snooze must be a relative duration (like 24h), not an absolute timestamp: an absolute time is meaningless for later adds".into(),
        ));
    } else if let Err(why) = parse_snooze(raw) {
        report.errors.push(Issue::new(
            path,
            snooze.line,
            format!("invalid defaults.stamps.snooze {}: {why}", go_quote(raw)),
        ));
    } else {
        report.warnings.push(Issue::new(
            path,
            snooze.line,
            "defaults.stamps.snooze snoozes every copied PR at add time: reminder_due stays suppressed until the snooze ends (copied schedules ignore snooze and still fire on time) (issue #11)".into(),
        ));
    }
}

/// Go `ParseDefaultsSnoozeDuration`: the w/d/h/m grammar (`1h30m`), else a Go
/// duration (`90m`). The result must be positive.
fn parse_snooze(raw: &str) -> Result<(), &'static str> {
    if raw.is_empty() {
        return Err("empty duration");
    }
    if spaced_duration(raw).is_some() {
        return Ok(());
    }
    match go_duration(raw) {
        Some(d) if d > 0.0 => Ok(()),
        _ => Err("want a positive relative duration like 24h or 1h30m"),
    }
}

/// The w/d/h/m snooze grammar: `<int><unit>` groups, each unit once, total > 0.
fn spaced_duration(s: &str) -> Option<f64> {
    let mut rest = s;
    let mut seen = HashSet::new();
    let mut total = 0.0;
    while !rest.is_empty() {
        let digits = rest.bytes().take_while(u8::is_ascii_digit).count();
        if digits == 0 {
            return None;
        }
        let n: i64 = rest[..digits].parse().ok()?;
        if !(1..=1_000_000).contains(&n) {
            return None;
        }
        let unit = *rest.as_bytes().get(digits)?;
        let secs = match unit {
            b'w' => 604_800.0,
            b'd' => 86_400.0,
            b'h' => 3_600.0,
            b'm' => 60.0,
            _ => return None,
        };
        if !seen.insert(unit) {
            return None;
        }
        total += n as f64 * secs;
        rest = &rest[digits + 1..];
    }
    (total > 0.0).then_some(total)
}

/// Go `time.ParseDuration`, in seconds. `None` when the text is not a duration.
pub fn go_duration(s: &str) -> Option<f64> {
    let (sign, mut rest) = match s.as_bytes().first() {
        Some(b'-') => (-1.0, &s[1..]),
        Some(b'+') => (1.0, &s[1..]),
        _ => (1.0, s),
    };
    if rest == "0" {
        return Some(0.0);
    }
    if rest.is_empty() {
        return None;
    }
    let mut total = 0.0;
    while !rest.is_empty() {
        let num_end = rest
            .find(|c: char| !(c.is_ascii_digit() || c == '.'))
            .unwrap_or(rest.len());
        let num = &rest[..num_end];
        if num.is_empty() || num == "." || num.matches('.').count() > 1 {
            return None;
        }
        let unit_end = rest[num_end..]
            .find(|c: char| c.is_ascii_digit() || c == '.')
            .map_or(rest.len(), |i| num_end + i);
        let unit = &rest[num_end..unit_end];
        let scale = match unit {
            "ns" => 1e-9,
            "us" | "\u{b5}s" | "\u{3bc}s" => 1e-6,
            "ms" => 1e-3,
            "s" => 1.0,
            "m" => 60.0,
            "h" => 3600.0,
            _ => return None,
        };
        total += num.parse::<f64>().ok()? * scale;
        rest = &rest[unit_end..];
    }
    Some(sign * total)
}
