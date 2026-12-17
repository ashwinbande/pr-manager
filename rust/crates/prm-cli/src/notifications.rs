//! `notifications list`: fired notifications in the retention window (Go `notifications_cmd.go`).

use crate::cli::Ctx;
use crate::flags::{self, Spec};
use chrono::Local;
use prm_core::{Notification, NotificationHistory, Time};
use serde::Serialize;

const USAGE: &str = "Usage: pr-manager notifications list [--json]\n\nPrint successfully fired notifications (live actions.log only), newest first, within the notifications_history_days window (config.yaml, default 3).\n";

#[derive(Serialize)]
struct Entry {
    timestamp: Time,
    title: String,
    body: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pr_url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    feature: String,
    source: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    action: String,
    event: String,
    scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    schedule: String,
    via: String,
}

#[derive(Serialize)]
struct View {
    notifications: Vec<Entry>,
    history_days: i64,
}

impl From<Notification> for Entry {
    fn from(n: Notification) -> Entry {
        Entry {
            timestamp: Time(n.ts),
            title: n.title,
            body: n.body,
            pr_url: n.pr_url,
            feature: n.feature,
            source: n.source,
            action: n.action,
            event: n.event,
            scope: n.scope,
            schedule: n.schedule,
            via: n.via,
        }
    }
}

/// `notifications [list ...]`
pub fn run(ctx: &Ctx, args: &[String]) -> i32 {
    let Some(sub) = args.first() else {
        return ctx.usage(
            "pr-manager notifications: missing subcommand (list)".into(),
            "Run 'pr-manager notifications --help' for usage",
        );
    };
    match sub.as_str() {
        "help" | "-h" | "--help" => {
            print!("{USAGE}");
            0
        }
        "list" => list(ctx, &args[1..]),
        other => ctx.usage(
            format!("pr-manager notifications: unknown subcommand {other:?}"),
            "Run 'pr-manager notifications --help' for usage",
        ),
    }
}

fn list(ctx: &Ctx, args: &[String]) -> i32 {
    if args.iter().any(|a| a == "-h" || a == "--help") {
        print!("{USAGE}");
        return 0;
    }
    let spec = Spec {
        values: &[],
        bools: &[],
    };
    match flags::parse(args, &spec) {
        Err(e) => {
            return ctx.usage(
                format!("pr-manager notifications list: {e}"),
                "Run 'pr-manager notifications --help' for usage",
            );
        }
        Ok(p) if !p.positional.is_empty() => {
            return ctx.usage(
                format!(
                    "pr-manager notifications list: unexpected argument {:?}",
                    p.positional[0]
                ),
                "Run 'pr-manager notifications --help' for usage",
            );
        }
        Ok(_) => {}
    }
    let history: NotificationHistory = match ctx.service().notification_history() {
        Ok(h) => h,
        Err(e) => return ctx.fail_core(&e),
    };
    if ctx.json() {
        let view = View {
            notifications: history.notifications.into_iter().map(Entry::from).collect(),
            history_days: history.history_days,
        };
        return ctx.success(&view, &[], &[]);
    }
    if history.notifications.is_empty() {
        println!(
            "(no notifications in the last {} days)",
            history.history_days
        );
        return 0;
    }
    for n in &history.notifications {
        let loc = if n.pr_url.is_empty() {
            n.feature.as_str()
        } else {
            n.pr_url.as_str()
        };
        let suffix = if loc.is_empty() {
            String::new()
        } else {
            format!(" {loc}")
        };
        let when = n.ts.with_timezone(&Local).format("%d %b %H:%M");
        println!("{when}  {} — {}{suffix}", n.title, n.body);
    }
    0
}
