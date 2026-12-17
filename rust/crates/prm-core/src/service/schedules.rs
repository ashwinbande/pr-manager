//! Schedule add/remove/list at feature, PR and defaults scope
//! (Go: `internal/core/schedules*.go`, `defaults_writers.go`).

use super::hooks::{Action, spec_scope, validate_kind};
use super::*;

/// An add-schedule request. `add_schedule_action` reads only the action fields.
#[derive(Debug, Default, Clone)]
pub struct ScheduleInput {
    pub cron: String,
    pub timezone: String,
    pub expiry: String,
    pub mode: Option<String>,
    /// The action, when given by flags.
    pub action: HookInput,
    /// The `--actions` form; wins over `action` when non-empty.
    pub actions: Vec<HookInput>,
}

#[derive(Debug, Default, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ScheduleActionSpec {
    pub command: Option<String>,
    pub notify: Option<NotifySpec>,
    pub timeout_seconds: Option<i64>,
}

impl ScheduleActionSpec {
    /// The action in flag form (Go `ScheduleActionSpec.Input`).
    pub fn input(&self) -> HookInput {
        HookInput::from_parts(&self.command, &self.notify, self.timeout_seconds)
    }
}

/// One item of a `--schedule` JSON array.
#[derive(Debug, Default, Clone, Deserialize)]
#[serde(default, deny_unknown_fields)]
pub struct ScheduleSpec {
    pub name: String,
    pub cron: String,
    pub timezone: String,
    pub expiry: String,
    pub mode: Option<String>,
    pub scope: String,
    pub actions: Vec<ScheduleActionSpec>,
}

#[derive(Debug, Default, Clone)]
pub(super) struct Schedule {
    cron: String,
    timezone: String,
    mode: String,
    expiry: String,
    actions: Vec<Action>,
}

impl Schedule {
    fn y(&self) -> Y {
        let mut out = vec![("cron".to_string(), s(&self.cron))];
        for (k, v) in [
            ("timezone", &self.timezone),
            ("mode", &self.mode),
            ("expiry", &self.expiry),
        ] {
            if !v.is_empty() {
                out.push((k.into(), s(v)));
            }
        }
        out.push((
            "actions".into(),
            Y::Seq(self.actions.iter().map(Action::y).collect()),
        ));
        Y::Map(out)
    }

    /// Strict read of a stored schedule, for the operations that edit its actions.
    fn read(node: &Value, kind: &str) -> Result<Schedule> {
        let bad = |m: String| {
            Error::usage(
                &format!("{kind}_invalid"),
                format!(
                    "{kind}.yaml: {}{m}",
                    if kind == "config" {
                        "defaults schedule: "
                    } else {
                        ""
                    }
                ),
                format!(
                    "Fix the malformed schedule entry in {kind}.yaml (remove and re-add the schedule); nothing was written"
                ),
            )
        };
        if !node.is_mapping() {
            return Err(bad(
                "schedule entry must be a mapping with cron and actions".into(),
            ));
        }
        for old in ["command", "timeout_seconds"] {
            if node.get(old).is_some_and(|v| !v.is_null()) {
                return Err(bad(format!(
                    "schedule entry carries top-level {old}:, which is no longer valid (schedules carry an actions: list); remove and re-add the schedule"
                )));
            }
        }
        let out = Schedule::header(node);
        if kind == "config" && !out.mode.is_empty() {
            return Err(bad(
                "mode is not allowed on defaults schedules (defaults use PR shape)".into(),
            ));
        }
        let Some(items) = node.get("actions").and_then(Value::as_sequence) else {
            return Err(bad("schedule entry must have an actions: list".into()));
        };
        if items.is_empty() {
            return Err(bad("schedule actions must not be empty".into()));
        }
        let mut out = out;
        for (i, item) in items.iter().enumerate() {
            let a = Action::read(item).map_err(|m| bad(format!("schedule action {i}: {m}")))?;
            if !a.mode.is_empty() {
                return Err(bad(format!(
                    "schedule action {i}: mode is not allowed inside schedule actions (the schedule-level mode governs all its actions)"
                )));
            }
            if a.notify.is_some() && a.timeout.is_some() {
                return Err(bad(format!(
                    "schedule action {i}: timeout_seconds is not allowed on notify actions"
                )));
            }
            out.actions.push(a);
        }
        Ok(out)
    }

    fn header(node: &Value) -> Schedule {
        Schedule {
            cron: str_of(node, "cron").into(),
            timezone: str_of(node, "timezone").into(),
            mode: str_of(node, "mode").into(),
            expiry: str_of(node, "expiry").into(),
            actions: vec![],
        }
    }
}

#[derive(Debug, Default, Clone, Serialize)]
pub struct ScheduleResult {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub cron: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub timezone: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub expiry: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mode: String,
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
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
}

impl ScheduleResult {
    fn new(
        place: &Place,
        name: &str,
        sched: &Schedule,
        affected: Option<&Action>,
    ) -> ScheduleResult {
        let mut r = ScheduleResult {
            scope: place.scope.into(),
            feature: place.feature.clone(),
            url: place.url.clone(),
            name: name.into(),
            cron: sched.cron.clone(),
            timezone: sched.timezone.clone(),
            expiry: sched.expiry.clone(),
            mode: sched.mode.clone(),
            ..Default::default()
        };
        match affected {
            Some(Action {
                notify: Some((title, body)),
                ..
            }) => {
                r.kind = "notify".into();
                r.notify_title = title.clone();
                r.notify_body = body.clone();
            }
            Some(a) => {
                r.command = a.command.clone();
                r.timeout_seconds = a.timeout;
            }
            None => {}
        }
        r
    }
}

#[derive(Debug, Clone, Serialize)]
pub struct ScheduleApplied {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub name: String,
}

#[derive(Debug, Serialize)]
pub struct ScheduleActionEntry {
    #[serde(skip_serializing_if = "String::is_empty")]
    pub kind: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub command: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_title: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub notify_body: String,
    pub timeout_seconds: i64,
}

/// A stored schedule. `next_due` is not computed here; that needs a cron
/// evaluator, which arrives with the daemon.
#[derive(Debug, Serialize)]
pub struct ScheduleListEntry {
    pub name: String,
    pub cron: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub timezone: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub expiry: String,
    pub actions: Vec<ScheduleActionEntry>,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub mode: String,
    pub last_fired_slot: Option<crate::Time>,
    /// The next slot after max(now, last fired); null when `error` is set.
    pub next_due: Option<crate::Time>,
    /// Cron or timezone problem in a hand-edited entry.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub error: String,
}

#[derive(Debug, Serialize)]
pub struct SchedulesView {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub schedules: Vec<ScheduleListEntry>,
}

pub(crate) fn validate_name(name: &str) -> Result<String> {
    let name = name.trim();
    if name.is_empty() {
        return Err(Error::usage(
            "invalid_schedule_name",
            "schedule name must not be empty",
            "Pass a non-empty schedule name",
        ));
    }
    if name.contains(['\r', '\n', '\t']) {
        return Err(Error::usage(
            "invalid_schedule_name",
            format!("invalid schedule name {name:?}: must not contain line breaks or tabs"),
            "",
        ));
    }
    Ok(name.to_string())
}

fn validate_action(input: &HookInput) -> Result<Action> {
    validate_kind(
        input,
        "schedule",
        "invalid_schedule_command",
        "Pass --command \"<shell>\" or --notify-body \"<text>\"",
    )?;
    Ok(input.action(""))
}

fn validate_schedule(scope: &str, input: &ScheduleInput) -> Result<Schedule> {
    let mut out = Schedule {
        cron: input.cron.trim().into(),
        timezone: input.timezone.trim().into(),
        ..Default::default()
    };
    if out.cron.is_empty() {
        return Err(Error::usage(
            "invalid_schedule_cron",
            "schedule cron must not be empty",
            "Pass --cron \"<5-field cron expr>\" (e.g. \"0 9 * * 1-5\")",
        ));
    }
    if let Err(e) = validate_cron(&out.cron, &out.timezone) {
        return Err(Error::usage(
            "invalid_schedule_cron",
            format!("invalid schedule cron/timezone: {e}"),
            "Use a 5-field cron expression (no @every, no embedded CRON_TZ=) and a valid --tz zone",
        ));
    }
    let inputs = if input.actions.is_empty() {
        std::slice::from_ref(&input.action)
    } else {
        &input.actions[..]
    };
    for i in inputs {
        let action = validate_action(i)?;
        if out.actions.iter().any(|p| p.same_payload(&action)) {
            return Err(Error::usage(
                "duplicate_schedule_action",
                "duplicate action in schedule actions list (identical kind/payload/timeout)",
                "Pass each action once; identical actions are not stored twice",
            ));
        }
        out.actions.push(action);
    }
    let expiry = input.expiry.trim();
    if !expiry.is_empty() {
        match super::scan::parse_expiry(expiry) {
            None => {
                return Err(Error::usage(
                    "invalid_schedule_expiry",
                    format!(
                        "invalid schedule expiry {:?} (want a duration like 1h, or 0 for no expiry)",
                        input.expiry
                    ),
                    "Pass --expiry <duration> (e.g. 1h, 30m) or omit it",
                ));
            }
            Some(true) => {}
            Some(false) => out.expiry = expiry.into(),
        }
    }
    match (scope, input.mode.as_deref()) {
        (_, None) | ("feature", Some("feature")) => {}
        ("feature", Some("per_pr")) => out.mode = "per_pr".into(),
        ("feature", Some(m)) => {
            return Err(Error::usage(
                "invalid_schedule_mode",
                format!("invalid schedule mode {m:?} (want feature or per_pr)"),
                "Pass --mode feature or --mode per_pr",
            ));
        }
        _ => {
            return Err(Error::usage(
                "invalid_schedule_mode",
                "mode is only valid on feature schedules",
                "Drop --mode for a PR schedule",
            ));
        }
    }
    Ok(out)
}

fn names_of(block: &Value) -> Vec<String> {
    let mut names: Vec<String> = block
        .as_mapping()
        .map(|m| m.keys().map(yamledit::key_text).collect())
        .unwrap_or_default();
    names.sort();
    names
}

fn not_found(scope: &str, name: &str, entry: &Value) -> Error {
    let names = names_of(&entry["schedules"]);
    let tail = if names.is_empty() {
        "; no schedules configured".to_string()
    } else {
        format!("; known schedules: {}", names.join(", "))
    };
    let hint = if scope == "pr" {
        "Run 'pr-manager pr list-schedules <PRREF>' to see its schedules"
    } else {
        "Run 'pr-manager feature list-schedules <name>' to see its schedules"
    };
    Error::usage(
        "schedule_not_found",
        format!("schedule {name:?} not found{tail}"),
        hint,
    )
}

pub(super) fn check_schedule_free(_scope: &str, name: &str, entry: &Value) -> Result<()> {
    if entry["schedules"].get(name).is_none() {
        return Ok(());
    }
    Err(Error::usage(
        "schedule_exists",
        format!(
            "schedule {name:?} already exists; known schedules: {}",
            names_of(&entry["schedules"]).join(", ")
        ),
        "Remove it first ('remove-schedule') or pick another name; add-schedule does not overwrite",
    ))
}

pub(super) fn add_schedule_on(
    doc: &mut Doc,
    path: &[Seg],
    scope: &str,
    name: &str,
    sched: &Schedule,
) -> Result<()> {
    let entry = yamledit::get(doc.value(), path)
        .cloned()
        .unwrap_or(Value::Null);
    check_schedule_free(scope, name, &entry)?;
    match &entry["schedules"] {
        Value::Mapping(_) => edit(doc.set(&sub(path, "schedules"), name, sched.y(), &[])),
        Value::Null => edit(doc.set(
            path,
            "schedules",
            Y::Map(vec![(name.into(), sched.y())]),
            order_of(scope),
        )),
        _ => Err(Error::usage(
            "tracking_invalid",
            "tracking.yaml: schedules must be a mapping",
            "Fix the schedules block in tracking.yaml; nothing was written",
        )),
    }
}

pub(super) struct PreparedSchedule {
    pub scope: &'static str,
    pub name: String,
    pub schedule: Schedule,
}

pub(super) fn prepare_schedules(
    specs: &[ScheduleSpec],
    default: &'static str,
) -> Result<Vec<PreparedSchedule>> {
    let mut out: Vec<PreparedSchedule> = Vec::new();
    for spec in specs {
        let scope = spec_scope(&spec.scope, default, "schedule")?;
        let name = validate_name(&spec.name)?;
        if spec.actions.is_empty() {
            return Err(Error::usage(
                "invalid_schedule_actions",
                format!("schedule {name:?} has no actions"),
                "Pass at least one action in the schedule's \"actions\" list",
            ));
        }
        if out.iter().any(|p| p.scope == scope && p.name == name) {
            return Err(Error::usage(
                "duplicate_schedule",
                format!("duplicate schedule {name:?} at {scope} scope in --schedule"),
                "Pass each schedule name once per scope",
            ));
        }
        let input = ScheduleInput {
            cron: spec.cron.clone(),
            timezone: spec.timezone.clone(),
            expiry: spec.expiry.clone(),
            mode: spec.mode.clone(),
            actions: spec
                .actions
                .iter()
                .map(|a| HookInput::from_parts(&a.command, &a.notify, a.timeout_seconds))
                .collect(),
            ..Default::default()
        };
        out.push(PreparedSchedule {
            schedule: validate_schedule(scope, &input)?,
            scope,
            name,
        });
    }
    Ok(out)
}

fn no_global() -> Error {
    Error::usage(
        "usage_error",
        "there are no global schedules",
        "Use a feature, a PR or the defaults template",
    )
}

impl Service {
    pub fn add_schedule(
        &self,
        scope: &Scope,
        name: &str,
        input: &ScheduleInput,
    ) -> Result<ScheduleResult> {
        let name = validate_name(name)?;
        let shape = match scope {
            Scope::Global => return Err(no_global()),
            Scope::Feature(_) => "feature",
            _ => "pr",
        };
        let sched = validate_schedule(shape, input)?;
        let place = self.place(scope)?;
        self.update_place(&place, |doc, path| {
            add_schedule_on(doc, path, place.scope, &name, &sched)
        })?;
        Ok(ScheduleResult::new(
            &place,
            &name,
            &sched,
            sched.actions.first(),
        ))
    }

    /// Adds a `--schedule`-shaped array to the defaults template, all or none.
    pub fn add_default_schedules(&self, specs: &[ScheduleSpec]) -> Result<Vec<ScheduleResult>> {
        if let Some(spec) = specs.iter().find(|s| !matches!(s.scope.trim(), "" | "pr")) {
            return Err(Error::usage(
                "invalid_schedule_scope",
                format!(
                    "defaults schedules are pr-shaped only: scope {:?} is not allowed",
                    spec.scope.trim()
                ),
                "Drop \"scope\" (or pass \"pr\") in defaults schedule specs",
            ));
        }
        let prepared = prepare_schedules(specs, "pr")?;
        let place = self.place(&Scope::Defaults)?;
        self.update_place(&place, |doc, path| {
            let mut out = vec![];
            for p in &prepared {
                add_schedule_on(doc, path, "defaults", &p.name, &p.schedule)?;
                out.push(ScheduleResult::new(
                    &place,
                    &p.name,
                    &p.schedule,
                    p.schedule.actions.first(),
                ));
            }
            Ok(out)
        })
    }

    /// Appends one action to a schedule; an identical action is a noop.
    pub fn add_schedule_action(
        &self,
        scope: &Scope,
        name: &str,
        input: &HookInput,
    ) -> Result<ScheduleResult> {
        let name = validate_name(name)?;
        let action = validate_action(input)?;
        if matches!(scope, Scope::Global) {
            return Err(no_global());
        }
        let place = self.place(scope)?;
        self.update_place(&place, |doc, path| {
            let entry = yamledit::get(doc.value(), path)
                .cloned()
                .unwrap_or(Value::Null);
            let Some(node) = entry["schedules"].get(name.as_str()) else {
                return Err(not_found(place.scope, &name, &entry));
            };
            let sched = Schedule::read(node, place.file_kind())?;
            let mut result = ScheduleResult::new(&place, &name, &sched, Some(&action));
            if sched.actions.iter().any(|a| a.same_payload(&action)) {
                result.noop = true;
                return Ok(result);
            }
            let actions = [sub(path, "schedules"), vec![K(&name), K("actions")]].concat();
            edit(doc.push(&actions, action.y(), None))?;
            Ok(result)
        })
    }

    /// Removes one action of a schedule. The last action cannot be removed.
    pub fn remove_schedule_action(
        &self,
        scope: &Scope,
        name: &str,
        index: Option<i64>,
    ) -> Result<ScheduleResult> {
        let name = validate_name(name)?;
        if matches!(scope, Scope::Global) {
            return Err(no_global());
        }
        let place = self.place(scope)?;
        self.update_place(&place, |doc, path| {
            let entry = yamledit::get(doc.value(), path).cloned().unwrap_or(Value::Null);
            let Some(node) = entry["schedules"].get(name.as_str()) else {
                return Err(not_found(place.scope, &name, &entry));
            };
            let sched = Schedule::read(node, place.file_kind())?;
            let count = sched.actions.len();
            let idx = match index {
                Some(i) => i,
                None if count > 1 => {
                    return Err(Error::usage("schedule_action_index_required", format!("schedule {name:?} has {count} actions: --index N is required (0-based)"), "Pass --index <0-based position in the schedule's actions>"));
                }
                None => 0,
            };
            if idx < 0 || idx as usize >= count {
                return Err(Error::usage("schedule_action_not_found", format!("schedule action index {idx} out of range for schedule {name:?} ({count} actions, 0-based)"), "Run list-schedules on this entry to see its schedules and actions"));
            }
            if count == 1 {
                return Err(Error::usage("last_schedule_action", format!("schedule {name:?} has only one action: removing the last action via remove-schedule-action is not allowed"), "Remove the schedule instead ('remove-schedule'), or add another action first"));
            }
            let actions = [sub(path, "schedules"), vec![K(&name), K("actions")]].concat();
            edit(doc.remove_item(&actions, idx as usize))?;
            Ok(ScheduleResult::new(&place, &name, &sched, Some(&sched.actions[idx as usize])))
        })
    }

    /// Removes a schedule. Works on malformed entries too, so they can be recovered.
    pub fn remove_schedule(&self, scope: &Scope, name: &str) -> Result<ScheduleResult> {
        let name = validate_name(name)?;
        if matches!(scope, Scope::Global) {
            return Err(no_global());
        }
        let place = self.place(scope)?;
        self.update_place(&place, |doc, path| {
            let entry = yamledit::get(doc.value(), path)
                .cloned()
                .unwrap_or(Value::Null);
            let Some(node) = entry["schedules"].get(name.as_str()) else {
                return Err(not_found(place.scope, &name, &entry));
            };
            let sched = Schedule::header(node);
            let first = seq_of(node, "actions")
                .iter()
                .find_map(|i| Action::read(i).ok());
            if names_of(&entry["schedules"]).len() > 1 {
                edit(doc.delete(&sub(path, "schedules"), &name, ""))?;
            } else {
                edit(doc.delete(
                    path,
                    "schedules",
                    &template(order_of(place.scope), "schedules"),
                ))?;
            }
            Ok(ScheduleResult::new(&place, &name, &sched, first.as_ref()))
        })
    }

    pub fn list_schedules(&self, scope: &Scope) -> Result<SchedulesView> {
        if matches!(scope, Scope::Global) {
            return Err(no_global());
        }
        let place = self.place(scope)?;
        let entry = self.entry(&place)?;
        let state = std::fs::read_to_string(self.dir.join("state.yaml"))
            .ok()
            .and_then(|t| serde_norway::from_str::<Value>(&t).ok())
            .unwrap_or(Value::Null);
        let slots = match place.scope {
            "feature" => &state["features"][place.feature.as_str()]["schedules"],
            "pr" => &state["prs"][place.url.as_str()]["schedules"],
            _ => &Value::Null,
        };
        let block = &entry["schedules"];
        let mut schedules = vec![];
        for name in names_of(block) {
            let node = &block[name.as_str()];
            let actions: Vec<Action> = seq_of(node, "actions")
                .iter()
                .filter_map(|i| Action::read(i).ok())
                .collect();
            if actions.is_empty() {
                continue;
            }
            let head = Schedule::header(node);
            let now = self.now();
            let last = slots
                .get(name.as_str())
                .and_then(|x| time_of(x, "last_fired_slot"))
                .map(|t| t.0.with_timezone(&chrono::Utc));
            let next = crate::cron::next_due(&head.cron, &head.timezone, last.as_ref(), &now);
            schedules.push(ScheduleListEntry {
                error: validate_cron(&head.cron, &head.timezone)
                    .err()
                    .unwrap_or_default(),
                next_due: next.ok().map(|t| {
                    let whole = chrono::DateTime::from_timestamp(t.timestamp(), 0).unwrap_or(t);
                    crate::Time(whole.fixed_offset())
                }),
                last_fired_slot: slots
                    .get(name.as_str())
                    .and_then(|x| time_of(x, "last_fired_slot")),
                mode: match (place.scope, head.mode.as_str()) {
                    ("feature", "") => "feature".into(),
                    ("feature", m) => m.into(),
                    _ => String::new(),
                },
                cron: head.cron,
                timezone: head.timezone,
                expiry: head.expiry,
                actions: actions
                    .into_iter()
                    .map(|a| {
                        let (kind, title, body) = match a.notify {
                            Some((t, b)) => ("notify".to_string(), t, b),
                            None => Default::default(),
                        };
                        ScheduleActionEntry {
                            kind,
                            command: a.command,
                            notify_title: title,
                            notify_body: body,
                            timeout_seconds: a.timeout.unwrap_or(0),
                        }
                    })
                    .collect(),
                name,
            });
        }
        Ok(SchedulesView {
            scope: place.scope.into(),
            feature: place.feature,
            url: place.url,
            schedules,
        })
    }
}
