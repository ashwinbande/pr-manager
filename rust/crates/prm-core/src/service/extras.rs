//! The `--hook` and `--schedule` items of one add or create
//! (Go: `internal/core/one_command.go`).

use super::hooks::*;
use super::pr::AddOptions;
use super::schedules::*;
use super::*;

/// The `--hook` and `--schedule` items of one add or create.
pub(super) struct Extras {
    pub hooks: Vec<PreparedHook>,
    pub schedules: Vec<PreparedSchedule>,
}

impl Extras {
    pub fn prepare(opts: &AddOptions, default: &'static str) -> Result<Extras> {
        Ok(Extras {
            hooks: prepare_hooks(&opts.hooks, default)?,
            schedules: prepare_schedules(&opts.schedules, default)?,
        })
    }

    pub fn is_empty(&self) -> bool {
        self.hooks.is_empty() && self.schedules.is_empty()
    }

    pub fn has_hooks(&self, scope: &str) -> bool {
        self.hooks.iter().any(|h| h.scope == scope)
    }

    pub fn has_schedules(&self, scope: &str) -> bool {
        self.schedules.iter().any(|x| x.scope == scope)
    }

    pub fn check_duplicates(&self, scope: &str, entry: &Value) -> Result<()> {
        for h in self.hooks.iter().filter(|h| h.scope == scope) {
            let have = event_hooks(entry, &h.event, "tracking")?;
            if index_of(scope, &h.event, &have, &h.action).is_some() {
                return Err(duplicate_hook(scope, &h.event));
            }
        }
        for x in self.schedules.iter().filter(|x| x.scope == scope) {
            check_schedule_free(scope, &x.name, entry)?;
        }
        Ok(())
    }

    pub fn apply(&self, doc: &mut Doc, path: &[Seg], scope: &str) -> Result<()> {
        for h in self.hooks.iter().filter(|h| h.scope == scope) {
            let (_, noop) = add_hook_on(doc, path, scope, "tracking", &h.event, &h.action)?;
            if noop {
                return Err(duplicate_hook(scope, &h.event));
            }
        }
        for x in self.schedules.iter().filter(|x| x.scope == scope) {
            add_schedule_on(doc, path, scope, &x.name, &x.schedule)?;
        }
        Ok(())
    }

    /// Where the items landed, read back from the written file.
    pub fn applied(
        &self,
        tracking: &Value,
        feature: &str,
        urls: &[String],
    ) -> (Vec<HookApplied>, Vec<ScheduleApplied>) {
        let f = feature_index(tracking, feature).map(|i| &features_of(tracking)[i]);
        let entries = |scope: &str| -> Vec<(String, &Value)> {
            if scope == "feature" {
                return f.map(|f| (String::new(), f)).into_iter().collect();
            }
            urls.iter()
                .filter_map(|u| {
                    let (fi, pi) = find_pr(tracking, u)?;
                    Some((u.clone(), &seq_of(&features_of(tracking)[fi], "prs")[pi]))
                })
                .collect()
        };
        let mut hooks = vec![];
        for h in &self.hooks {
            for (url, entry) in entries(h.scope) {
                let have = event_hooks(entry, &h.event, "tracking").unwrap_or_default();
                if let Some(index) = index_of(h.scope, &h.event, &have, &h.action) {
                    hooks.push(HookApplied {
                        scope: h.scope.into(),
                        url,
                        event: h.event.clone(),
                        index,
                    });
                }
            }
        }
        let mut schedules = vec![];
        for x in &self.schedules {
            for (url, entry) in entries(x.scope) {
                if entry["schedules"].get(x.name.as_str()).is_some() {
                    schedules.push(ScheduleApplied {
                        scope: x.scope.into(),
                        url,
                        name: x.name.clone(),
                    });
                }
            }
        }
        (hooks, schedules)
    }
}
