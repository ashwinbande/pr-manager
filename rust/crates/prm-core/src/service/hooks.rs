//! Hook add/remove/list at feature, PR and defaults scope
//! (Go: `internal/core/entry_hooks*.go`, `defaults_writers.go`).

use super::*;

/// One command or notify action, as given by flags or JSON.
#[derive(Debug, Default, Clone)]
pub struct HookInput {
    pub command: Option<String>,
    pub notify_title: Option<String>,
    pub notify_body: Option<String>,
    pub timeout: Option<i64>,
    pub mode: Option<String>,
}

#[derive(Debug, Default, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct NotifySpec {
    pub title: Option<String>,
    pub body: Option<String>,
}

/// One item of a `--hook` JSON array.
#[derive(Debug, Default, Clone, Deserialize)]
#[serde(default, deny_unknown_fields)]
pub struct HookSpec {
    pub event: String,
    pub scope: String,
    pub command: Option<String>,
    pub notify: Option<NotifySpec>,
    pub timeout_seconds: Option<i64>,
    pub mode: Option<String>,
}

impl HookInput {
    pub(super) fn from_parts(
        command: &Option<String>,
        notify: &Option<NotifySpec>,
        timeout: Option<i64>,
    ) -> HookInput {
        HookInput {
            command: command.clone(),
            notify_body: notify.as_ref().map(|n| n.body.clone().unwrap_or_default()),
            notify_title: notify.as_ref().and_then(|n| n.title.clone()),
            timeout,
            mode: None,
        }
    }

    pub(super) fn is_notify(&self) -> bool {
        self.notify_body.is_some() || self.title_present()
    }

    fn title_present(&self) -> bool {
        self.notify_title
            .as_deref()
            .is_some_and(|t| !t.trim().is_empty())
    }

    /// The stored form of a validated input.
    pub(super) fn action(&self, mode: &str) -> Action {
        if self.is_notify() {
            Action {
                notify: Some((
                    if self.title_present() {
                        self.notify_title.clone().unwrap_or_default()
                    } else {
                        String::new()
                    },
                    self.notify_body.clone().unwrap_or_default(),
                )),
                mode: mode.into(),
                ..Default::default()
            }
        } else {
            Action {
                command: self.command.clone().unwrap_or_default(),
                timeout: self.timeout,
                mode: mode.into(),
                notify: None,
            }
        }
    }
}

/// A stored hook or schedule action: a shell command or a notification.
#[derive(Debug, Default, Clone, PartialEq)]
pub(super) struct Action {
    pub command: String,
    /// (title, body); an empty title is the runtime default.
    pub notify: Option<(String, String)>,
    pub timeout: Option<i64>,
    pub mode: String,
}

pub(super) fn effective_title(title: &str) -> &str {
    if title.trim().is_empty() {
        "pr-manager"
    } else {
        title
    }
}

impl Action {
    pub fn same_payload(&self, other: &Action) -> bool {
        let kind = match (&self.notify, &other.notify) {
            (Some(a), Some(b)) => a.1 == b.1 && effective_title(&a.0) == effective_title(&b.0),
            (None, None) => self.command == other.command,
            _ => false,
        };
        kind && self.timeout == other.timeout
    }

    pub fn payload_entries(&self) -> Vec<(String, Y)> {
        match &self.notify {
            Some((title, body)) => {
                let mut n = Vec::new();
                if !title.is_empty() {
                    n.push(("title".to_string(), s(title)));
                }
                n.push(("body".to_string(), s(body)));
                vec![("notify".into(), Y::Map(n))]
            }
            None => vec![("command".into(), s(&self.command))],
        }
    }

    pub fn y(&self) -> Y {
        let mut out = self.payload_entries();
        if let Some(t) = self.timeout {
            out.push(("timeout_seconds".into(), Y::Int(t)));
        }
        if !self.mode.is_empty() {
            out.push(("mode".into(), s(&self.mode)));
        }
        Y::Map(out)
    }

    /// Decodes a stored item, rejecting anything that is not exactly one kind.
    pub fn read(item: &Value) -> std::result::Result<Action, String> {
        if !item.is_mapping() {
            return Err("hook entry must be a mapping with a command or notify".into());
        }
        let present = |k: &str| item.get(k).filter(|v| !v.is_null());
        let mut out = Action::default();
        match (present("command"), present("notify")) {
            (Some(_), Some(_)) => return Err("hook entry must have either command or notify, not both (found both command and notify)".into()),
            (None, None) => return Err("hook entry must have command or notify".into()),
            (Some(c), None) => {
                if c.is_mapping() || c.is_sequence() {
                    return Err("hook command must be a string".into());
                }
                out.command = yamledit::key_text(c);
            }
            (None, Some(n)) => {
                if !n.is_mapping() {
                    return Err("notify must be a mapping with title and body".into());
                }
                let body = n.get("body").and_then(Value::as_str);
                let Some(body) = body else {
                    return Err("notify body must be a string (notify body is required)".into());
                };
                if body.trim().is_empty() {
                    return Err("notify body must not be empty".into());
                }
                out.notify = Some((str_of(n, "title").into(), body.into()));
            }
        }
        if let Some(t) = present("timeout_seconds") {
            match t.as_i64() {
                Some(n) => out.timeout = Some(n),
                None => {
                    return Err(format!(
                        "hook timeout_seconds {:?} is not an integer",
                        yamledit::key_text(t)
                    ));
                }
            }
        }
        out.mode = str_of(item, "mode").into();
        Ok(out)
    }
}

#[derive(Debug, Default, Clone, Serialize)]
pub struct HookResult {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub event: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_body: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timeout_seconds: Option<i64>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mode: String,
    pub index: usize,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
}

impl HookResult {
    fn new(place: &Place, event: &str, a: &Action, index: usize) -> HookResult {
        let mut r = HookResult {
            scope: place.scope.into(),
            feature: place.feature.clone(),
            url: place.url.clone(),
            event: event.into(),
            timeout_seconds: a.timeout,
            mode: a.mode.clone(),
            index,
            ..Default::default()
        };
        match &a.notify {
            Some((title, body)) => {
                r.kind = "notify".into();
                r.notify_title = title.clone();
                r.notify_body = body.clone();
            }
            None => r.command = a.command.clone(),
        }
        r
    }
}

#[derive(Debug, Serialize)]
pub struct HookListEntry {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_body: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub timeout_seconds: Option<i64>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mode: String,
}

#[derive(Debug, Serialize)]
pub struct HookEventView {
    pub event: String,
    pub commands: Vec<HookListEntry>,
}

#[derive(Debug, Serialize)]
pub struct HookScopeView {
    pub scope: String,
    pub events: Vec<HookEventView>,
}

#[derive(Debug, Serialize)]
pub struct HooksView {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub scopes: Vec<HookScopeView>,
}

#[derive(Debug, Clone, Serialize)]
pub struct HookApplied {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub event: String,
    pub index: usize,
}

fn is_feature_event(event: &str) -> bool {
    FEATURE_EVENTS.contains(&event)
}

fn effective_mode<'a>(scope: &str, event: &str, mode: &'a str) -> &'a str {
    match (scope, mode) {
        ("feature", "") if is_feature_event(event) => "feature",
        ("feature", "") => "per_pr",
        ("feature", m) => m,
        _ => "",
    }
}

fn same_hook(scope: &str, event: &str, a: &Action, b: &Action) -> bool {
    a.same_payload(b)
        && effective_mode(scope, event, &a.mode) == effective_mode(scope, event, &b.mode)
}

/// Checks a command-or-notify input. `what` is "hook" or "action"; `empty_code`
/// is the code for a missing or unsafe command.
pub(super) fn validate_kind(
    input: &HookInput,
    what: &str,
    empty_code: &str,
    empty_hint: &str,
) -> Result<()> {
    let e = |code: &str, m: String, hint: &str| Err(Error::usage(code, m, hint));
    let plain_hint = "Use plain {{placeholder}} tokens; quotes are literal text in notify";
    if input.command.is_some() && input.is_notify() {
        return e("conflicting_hook_kinds", "--command and --notify-body/--notify-title are mutually exclusive (pass exactly one action kind)".into(), "Pass --command \"<shell>\" OR --notify-body \"<text>\" [--notify-title \"<title>\"]");
    }
    if input.is_notify() {
        let Some(body) = &input.notify_body else {
            return e(
                "invalid_notify_body",
                "--notify-title requires --notify-body (a notify action needs a body)".into(),
                "Pass --notify-body \"<text>\"",
            );
        };
        if body.trim().is_empty() {
            return e(
                "invalid_notify_body",
                "notify body must not be empty".into(),
                "Pass a non-empty --notify-body \"<text>\"",
            );
        }
        if input.timeout.is_some() {
            let noun = if what == "hook" { "hook" } else { "action" };
            return e(
                "invalid_timeout",
                "--timeout is not allowed on notify actions (notify has no timeout)".into(),
                &format!("Drop --timeout for a --notify-body {noun}"),
            );
        }
        if let Some(title) = input
            .notify_title
            .as_deref()
            .filter(|t| !t.trim().is_empty())
        {
            let problems = scan_plain_text(title);
            if !problems.is_empty() {
                return e(
                    "invalid_notify_title",
                    format!("invalid notify title {title:?}: {}", problems.join("; ")),
                    plain_hint,
                );
            }
        }
        let problems = scan_plain_text(body);
        if !problems.is_empty() {
            return e(
                "invalid_notify_body",
                format!("invalid notify body {body:?}: {}", problems.join("; ")),
                plain_hint,
            );
        }
        return Ok(());
    }
    let command = input.command.as_deref().unwrap_or("");
    if command.trim().is_empty() {
        return e(
            empty_code,
            format!("{what} command must not be empty"),
            empty_hint,
        );
    }
    let problems = scan_command(command);
    if !problems.is_empty() {
        return e(
            empty_code,
            format!(
                "invalid {what} command {command:?}: {}",
                problems.join("; ")
            ),
            "Use bare {{placeholder}} tokens (never quoted) and known $PR_MANAGER_* env vars",
        );
    }
    if let Some(t) = input.timeout.filter(|t| *t <= 0) {
        return e(
            "invalid_timeout",
            format!("{what} timeout must be positive, got {t}"),
            "Pass --timeout <positive seconds> or omit --timeout",
        );
    }
    Ok(())
}

/// Validates an add-hook request and returns the `mode:` value to store.
pub(super) fn validate_hook(scope: &str, event: &str, input: &HookInput) -> Result<&'static str> {
    validate_kind(
        input,
        "hook",
        "invalid_hook_command",
        "Pass --command \"<shell>\"",
    )?;
    let e = |code: &str, m: String, hint: String| Err(Error::usage(code, m, hint));
    if event == "schedule_due" {
        return e("event_not_bindable", "schedule_due is not a hook-bindable event at any scope (schedules carry their own command)".into(), "Bind a PR or feature event instead".into());
    }
    if !PR_EVENTS.contains(&event) && !is_feature_event(event) {
        let known = [PR_EVENTS, FEATURE_EVENTS].concat().join(", ");
        return e(
            "unknown_event",
            format!("unknown hook event {event:?}; known events: {known}"),
            "Pass a known PR or feature event name".into(),
        );
    }
    if event == REVIEW_EVENT {
        return e(
            "event_not_bindable",
            format!("{REVIEW_EVENT} is global-only (config.yaml hooks)"),
            "Put the hook under hooks: in config.yaml".into(),
        );
    }
    if scope == "pr" {
        if is_feature_event(event) {
            return e(
                "event_not_bindable",
                format!(
                    "feature event {event:?} cannot be bound on a PR hook (feature events bind at global and feature scope only)"
                ),
                format!(
                    "Add the hook at feature scope: pr-manager feature add-hook <name> {event} --command \"<shell>\" --mode feature"
                ),
            );
        }
        if input.mode.is_some() {
            return e(
                "invalid_hook_mode",
                "mode is only valid on feature hooks".into(),
                "Drop --mode for a PR hook".into(),
            );
        }
        return Ok("");
    }
    match input.mode.as_deref() {
        None => Ok(if is_feature_event(event) {
            "feature"
        } else {
            ""
        }),
        Some("feature") => Ok("feature"),
        Some("per_pr") if is_feature_event(event) => e(
            "invalid_hook_mode",
            format!(
                "mode: per_pr on feature-event hook {event:?} is not allowed (feature-event hooks always run once per feature)"
            ),
            "Pass --mode feature".into(),
        ),
        Some("per_pr") => Ok(""),
        Some(m) => e(
            "invalid_hook_mode",
            format!("invalid hook mode {m:?} (want per_pr or feature)"),
            "Pass --mode per_pr or --mode feature".into(),
        ),
    }
}

/// The stored hooks of one event on a decoded entry.
pub(super) fn event_hooks(entry: &Value, event: &str, kind: &str) -> Result<Vec<Action>> {
    let invalid = |m: String| {
        Error::usage(
            &format!("{kind}_invalid"),
            format!("{kind}.yaml: {m}"),
            format!("Fix the malformed hook entry in {kind}.yaml; nothing was written"),
        )
    };
    let block = &entry["hooks"];
    if !block.is_null() && !block.is_mapping() {
        return Err(invalid("hooks must be a mapping".into()));
    }
    match block.get(event) {
        None | Some(Value::Null) => Ok(vec![]),
        Some(Value::Sequence(items)) => items
            .iter()
            .map(|i| Action::read(i).map_err(invalid))
            .collect(),
        Some(_) => Err(invalid(
            "hooks for an event must be a list of commands".into(),
        )),
    }
}

pub(super) fn index_of(scope: &str, event: &str, list: &[Action], want: &Action) -> Option<usize> {
    list.iter()
        .position(|have| same_hook(scope, event, have, want))
}

/// Appends a hook on the entry at `path`. Returns (index, already present).
pub(super) fn add_hook_on(
    doc: &mut Doc,
    path: &[Seg],
    scope: &str,
    kind: &str,
    event: &str,
    hook: &Action,
) -> Result<(usize, bool)> {
    let entry = yamledit::get(doc.value(), path)
        .cloned()
        .unwrap_or(Value::Null);
    let existing = event_hooks(&entry, event, kind)?;
    if let Some(i) = index_of(scope, event, &existing, hook) {
        return Ok((i, true));
    }
    let block = sub(path, "hooks");
    if !entry["hooks"].is_mapping() {
        edit(doc.set(
            path,
            "hooks",
            Y::Map(vec![(event.into(), Y::Seq(vec![hook.y()]))]),
            order_of(scope),
        ))?;
    } else if existing.is_empty() {
        edit(doc.set(&block, event, Y::Seq(vec![hook.y()]), &[]))?;
    } else {
        edit(doc.push(&sub(&block, event), hook.y(), None))?;
    }
    Ok((existing.len(), false))
}

impl Service {
    pub fn add_hook(&self, scope: &Scope, event: &str, input: &HookInput) -> Result<HookResult> {
        let shape = if matches!(scope, Scope::Feature(_)) {
            "feature"
        } else {
            "pr"
        };
        let mode = validate_hook(shape, event, input)?;
        let hook = input.action(mode);
        if matches!(scope, Scope::Global) {
            return Err(no_global("hooks"));
        }
        let place = self.place(scope)?;
        let entry = self.entry(&place)?;
        let hooks = event_hooks(&entry, event, place.file_kind())?;
        if let Some(i) = index_of(place.scope, event, &hooks, &hook) {
            let mut r = HookResult::new(&place, event, &hook, i);
            r.noop = true;
            return Ok(r);
        }
        let (index, _) = self.update_place(&place, |doc, path| {
            add_hook_on(doc, path, place.scope, place.file_kind(), event, &hook)
        })?;
        Ok(HookResult::new(&place, event, &hook, index))
    }

    /// Adds a `--hook`-shaped array to the defaults template, all or none;
    /// an identical hook already present is an error.
    pub fn add_default_hooks(&self, specs: &[HookSpec]) -> Result<Vec<HookResult>> {
        if let Some(spec) = specs.iter().find(|s| !matches!(s.scope.trim(), "" | "pr")) {
            return Err(Error::usage(
                "invalid_hook_scope",
                format!(
                    "defaults hooks are pr-shaped only: scope {:?} is not allowed",
                    spec.scope.trim()
                ),
                "Drop \"scope\" (or pass \"pr\") in defaults hook specs",
            ));
        }
        let prepared = prepare_hooks(specs, "pr")?;
        let place = self.place(&Scope::Defaults)?;
        self.update_place(&place, |doc, path| {
            let mut out = vec![];
            for h in &prepared {
                let (index, noop) = add_hook_on(doc, path, "pr", "config", &h.event, &h.action)?;
                if noop {
                    return Err(duplicate_hook("pr", &h.event));
                }
                out.push(HookResult::new(&place, &h.event, &h.action, index));
            }
            Ok(out)
        })
    }

    /// Removes one hook. `index` is required when the event has several.
    pub fn remove_hook(
        &self,
        scope: &Scope,
        event: &str,
        index: Option<i64>,
    ) -> Result<HookResult> {
        if matches!(scope, Scope::Global) {
            return Err(no_global("hooks"));
        }
        let place = self.place(scope)?;
        self.update_place(&place, |doc, path| {
            let entry = yamledit::get(doc.value(), path)
                .cloned()
                .unwrap_or(Value::Null);
            let hooks = event_hooks(&entry, event, place.file_kind())?;
            let defaults = place.scope == "defaults";
            let not_found = |m: String| {
                let hint = if defaults {
                    "Run 'pr-manager config defaults list-hooks' to see the template hooks and indexes"
                } else {
                    "Run list-hooks on this entry to see its hooks and indexes"
                };
                Error::usage("hook_not_found", m, hint)
            };
            if hooks.is_empty() {
                let what = if defaults { "defaults hooks" } else { "hooks" };
                return Err(not_found(format!(
                    "no {what} configured for event {event:?}"
                )));
            }
            let idx = match index {
                Some(i) => i,
                None if hooks.len() > 1 => {
                    return Err(Error::usage(
                        "hook_index_required",
                        format!(
                            "event {event:?} has {} hooks: --index N is required (0-based)",
                            hooks.len()
                        ),
                        "Pass --index <0-based position in the event's list>",
                    ));
                }
                None => 0,
            };
            if idx < 0 || idx as usize >= hooks.len() {
                return Err(not_found(format!(
                    "hook index {idx} out of range for event {event:?} ({} hooks, 0-based)",
                    hooks.len()
                )));
            }
            let idx = idx as usize;
            let block = sub(path, "hooks");
            let events = entry["hooks"].as_mapping().map_or(0, |m| m.len());
            if hooks.len() > 1 {
                edit(doc.remove_item(&sub(&block, event), idx))?;
            } else if events > 1 {
                edit(doc.delete(&block, event, ""))?;
            } else {
                edit(doc.delete(path, "hooks", &template(order_of(place.scope), "hooks")))?;
            }
            let mut removed = hooks[idx].clone();
            if place.scope == "feature" {
                removed.mode = match effective_mode("feature", event, &removed.mode) {
                    "feature" => "feature".into(),
                    _ => String::new(),
                };
            }
            Ok(HookResult::new(&place, event, &removed, idx))
        })
    }

    /// Hooks grouped by scope: global first, then feature, then PR, as far as `scope` reaches.
    pub fn list_hooks(&self, scope: &Scope) -> Result<HooksView> {
        let place = self.place(scope)?;
        let mut scopes = Vec::new();
        if place.scope != "defaults" {
            scopes.push(scope_view("global", &self.config()?["hooks"]));
        }
        match place.scope {
            "defaults" => scopes.push(scope_view("defaults", &self.entry(&place)?["hooks"])),
            "feature" => scopes.push(scope_view("feature", &self.entry(&place)?["hooks"])),
            "pr" => {
                let tr = self.tracking()?;
                let (fi, pi) = find_pr(&tr, &place.url).ok_or_else(|| pr_gone(&place.url))?;
                let f = &features_of(&tr)[fi];
                scopes.push(scope_view("feature", &f["hooks"]));
                scopes.push(scope_view("pr", &seq_of(f, "prs")[pi]["hooks"]));
            }
            _ => {}
        }
        Ok(HooksView {
            scope: place.scope.into(),
            feature: place.feature,
            url: place.url,
            scopes,
        })
    }
}

fn no_global(what: &str) -> Error {
    Error::usage(
        "usage_error",
        format!("global {what} have no writer; edit config.yaml by hand"),
        "",
    )
}

fn scope_view(scope: &str, block: &Value) -> HookScopeView {
    let mut names: Vec<String> = block
        .as_mapping()
        .map(|m| m.keys().map(yamledit::key_text).collect())
        .unwrap_or_default();
    let rank = |e: &String| {
        let all = PR_EVENTS.iter().chain(FEATURE_EVENTS);
        all.clone().position(|k| k == e).unwrap_or(usize::MAX)
    };
    names.sort_by(|a, b| (rank(a), a).cmp(&(rank(b), b)));
    let events = names
        .into_iter()
        .map(|event| HookEventView {
            commands: block[event.as_str()]
                .as_sequence()
                .into_iter()
                .flatten()
                .filter_map(|item| Action::read(item).ok())
                .map(|a| {
                    let (kind, title, body) = match &a.notify {
                        Some((t, b)) => ("notify".to_string(), t.clone(), b.clone()),
                        None => Default::default(),
                    };
                    HookListEntry {
                        kind,
                        command: a.command,
                        notify_title: title,
                        notify_body: body,
                        timeout_seconds: a.timeout,
                        mode: if scope == "feature" {
                            effective_mode(scope, &event, &a.mode).into()
                        } else {
                            String::new()
                        },
                    }
                })
                .collect(),
            event,
        })
        .collect();
    HookScopeView {
        scope: scope.into(),
        events,
    }
}

pub(super) struct PreparedHook {
    pub scope: &'static str,
    pub event: String,
    pub action: Action,
}

pub(super) fn duplicate_hook(scope: &str, event: &str) -> Error {
    Error::usage(
        "duplicate_hook",
        format!(
            "hook for event {event:?} already exists at {scope} scope (identical hooks are not stored twice on this path)"
        ),
        "Remove the duplicate from --hook, or use 'remove-hook' first",
    )
}

pub(super) fn spec_scope(raw: &str, default: &'static str, what: &str) -> Result<&'static str> {
    match raw.trim() {
        "" => Ok(default),
        "pr" => Ok("pr"),
        "feature" => Ok("feature"),
        other => Err(Error::usage(
            &format!("invalid_{what}_scope"),
            format!("invalid {what} scope {other:?} (want pr or feature)"),
            "Pass \"scope\":\"pr\" or \"scope\":\"feature\", or omit scope for the command default",
        )),
    }
}

pub(super) fn prepare_hooks(
    specs: &[HookSpec],
    default: &'static str,
) -> Result<Vec<PreparedHook>> {
    let mut out: Vec<PreparedHook> = Vec::new();
    for spec in specs {
        let scope = spec_scope(&spec.scope, default, "hook")?;
        let mut input = HookInput::from_parts(&spec.command, &spec.notify, spec.timeout_seconds);
        input.mode = spec.mode.clone();
        let action = input.action(validate_hook(scope, &spec.event, &input)?);
        if out.iter().any(|p| {
            p.scope == scope
                && p.event == spec.event
                && same_hook(scope, &spec.event, &p.action, &action)
        }) {
            return Err(duplicate_hook(scope, &spec.event));
        }
        out.push(PreparedHook {
            scope,
            event: spec.event.clone(),
            action,
        });
    }
    Ok(out)
}
