//! Vars set/unset/list at global, feature, PR and defaults scope
//! (Go: `internal/core/vars.go`, `defaults_writers.go`).

use super::*;
use std::collections::BTreeMap;

const MAX_RENDER_BYTES: usize = 128 << 10;

/// One `key=value` to store: a string, or a list of strings.
#[derive(Debug, Clone)]
pub struct VarAssignment {
    pub(super) key: String,
    value: std::result::Result<String, Vec<String>>,
}

impl VarAssignment {
    /// A list value as given (no comma split, no key check; core checks the key on write).
    pub fn from_list(key: &str, list: Vec<String>) -> VarAssignment {
        VarAssignment {
            key: key.to_string(),
            value: Err(list),
        }
    }

    /// `as_list` splits `raw` on commas, keeping empty segments.
    pub fn new(key: &str, raw: &str, as_list: bool) -> Result<VarAssignment> {
        if !is_valid_var_key(key) {
            return Err(Error::usage(
                "invalid_var_key",
                format!("invalid var key {key:?} (want [A-Za-z0-9_-]+)"),
                "Use letters, digits, '_' or '-' in var keys",
            ));
        }
        if raw.len() > MAX_RENDER_BYTES {
            return Err(Error::usage(
                "invalid_var",
                format!("var {key:?}: var value exceeds max rendered size 128 KiB"),
                "Keep each rendered var value at or under 128 KiB",
            ));
        }
        Ok(VarAssignment {
            key: key.into(),
            value: if as_list {
                Err(raw.split(',').map(String::from).collect())
            } else {
                Ok(raw.into())
            },
        })
    }

    fn y(&self) -> Y {
        match &self.value {
            Ok(v) => s(v),
            Err(items) => Y::Seq(items.iter().map(|i| s(i)).collect()),
        }
    }

    fn json(&self) -> serde_json::Value {
        match &self.value {
            Ok(v) => v.clone().into(),
            Err(items) => items.clone().into(),
        }
    }

    /// Same value for noop purposes: scalars compare by text, so `7` equals `"7"`.
    fn same_as(&self, stored: &Value) -> bool {
        let text = |v: &Value| {
            (!v.is_null() && !v.is_mapping() && !v.is_sequence()).then(|| yamledit::key_text(v))
        };
        match (&self.value, stored) {
            (Ok(v), _) => text(stored).as_deref() == Some(v.as_str()),
            (Err(items), Value::Sequence(q)) => {
                items.len() == q.len()
                    && items
                        .iter()
                        .zip(q)
                        .all(|(a, b)| text(b).as_deref() == Some(a.as_str()))
            }
            _ => false,
        }
    }
}

pub(super) fn validate_assignments(list: &[VarAssignment]) -> Result<()> {
    for (i, a) in list.iter().enumerate() {
        if list[..i].iter().any(|b| b.key == a.key) {
            return Err(Error::usage(
                "invalid_var",
                format!("var {:?} given more than once", a.key),
                "Pass each var key once per invocation",
            ));
        }
    }
    Ok(())
}

/// Rejects a new key whose env name is already taken by a different key in `scopes`.
pub(super) fn check_var_collisions(list: &[VarAssignment], scopes: &[&Value]) -> Result<()> {
    let existing = scopes
        .iter()
        .filter_map(|v| v.as_mapping())
        .flat_map(|m| m.keys().map(yamledit::key_text));
    let all: Vec<String> = existing.chain(list.iter().map(|a| a.key.clone())).collect();
    for a in list {
        let env = var_env_name(&a.key);
        if let Some(other) = all.iter().find(|k| **k != a.key && var_env_name(k) == env) {
            return Err(Error::usage(
                "var_env_collision",
                format!(
                    "var key {:?} collides with {other:?}: both normalise to env name {env}",
                    a.key
                ),
                "Rename one key so each var has a unique env name in the effective set",
            ));
        }
    }
    Ok(())
}

pub(super) fn y_vars(list: &[VarAssignment]) -> Value {
    let mut m = serde_norway::Mapping::new();
    for a in list {
        m.insert(a.key.clone().into(), Value::Null);
    }
    Value::Mapping(m)
}

pub(super) fn set_var_on(
    doc: &mut Doc,
    path: &[Seg],
    scope: &str,
    kind: &str,
    a: &VarAssignment,
) -> Result<()> {
    set_var_y(doc, path, scope, kind, &a.key, a.y())
}

pub(super) fn set_var_y(
    doc: &mut Doc,
    path: &[Seg],
    scope: &str,
    kind: &str,
    key: &str,
    v: Y,
) -> Result<()> {
    let block = yamledit::get(doc.value(), path).map_or(Value::Null, |e| e["vars"].clone());
    match block {
        Value::Mapping(_) => edit(doc.set(&sub(path, "vars"), key, v, &[])),
        Value::Null => edit(doc.set(path, "vars", Y::Map(vec![(key.into(), v)]), order_of(scope))),
        _ => Err(Error::usage(
            &format!("{kind}_invalid"),
            format!("{kind}.yaml: vars must be a mapping"),
            format!("Fix the vars block in {kind}.yaml; nothing was written"),
        )),
    }
}

#[derive(Debug, Serialize)]
pub struct VarResult {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    pub key: String,
    /// Null on unset.
    pub value: serde_json::Value,
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    pub noop: bool,
}

type VarMap = BTreeMap<String, serde_json::Value>;

/// Per-scope vars plus the cumulative effective columns. Columns deeper than
/// the queried scope are `None`.
#[derive(Debug, Serialize)]
pub struct VarsView {
    pub scope: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub url: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub feature: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub global: Option<VarMap>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub feature_vars: Option<VarMap>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub pr_vars: Option<VarMap>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub effective_global: Option<VarMap>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub effective_feature: Option<VarMap>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub effective_pr: Option<VarMap>,
    /// Key -> the scope that wins for it.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub sources: Option<BTreeMap<String, String>>,
    /// Only set for `Scope::Defaults`.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub vars: Option<VarMap>,
}

fn to_json(v: &Value) -> serde_json::Value {
    match v {
        Value::Null => serde_json::Value::Null,
        Value::Sequence(q) => q.iter().map(to_json).collect(),
        Value::Mapping(m) => serde_json::Value::Object(
            m.iter()
                .map(|(k, v)| (yamledit::key_text(k), to_json(v)))
                .collect(),
        ),
        Value::Tagged(t) => to_json(&t.value),
        scalar => yamledit::key_text(scalar).into(),
    }
}

pub(crate) fn var_map(v: &Value) -> VarMap {
    v.as_mapping()
        .map(|m| {
            m.iter()
                .map(|(k, v)| (yamledit::key_text(k), to_json(v)))
                .collect()
        })
        .unwrap_or_default()
}

impl Service {
    fn var_result(place: &Place, key: &str, value: serde_json::Value, noop: bool) -> VarResult {
        VarResult {
            scope: place.scope.into(),
            feature: place.feature.clone(),
            url: place.url.clone(),
            key: key.into(),
            value,
            noop,
        }
    }

    /// The var maps a new key at `place` must not collide with.
    fn collision_scopes(
        &self,
        place: &Place,
        config: &Value,
        root: &Value,
        entry: &Value,
    ) -> Vec<Value> {
        let _ = self;
        match place.scope {
            "pr" => {
                let f = find_pr(root, &place.url)
                    .map_or(Value::Null, |(fi, _)| features_of(root)[fi]["vars"].clone());
                vec![config["vars"].clone(), f, entry["vars"].clone()]
            }
            "feature" => vec![config["vars"].clone(), entry["vars"].clone()],
            _ => vec![entry["vars"].clone()],
        }
    }

    pub fn set_var(&self, scope: &Scope, a: &VarAssignment) -> Result<VarResult> {
        Ok(self.set_vars(scope, std::slice::from_ref(a))?.remove(0))
    }

    /// Sets several vars in one write, all or none. A value already stored is a noop.
    pub fn set_vars(&self, scope: &Scope, list: &[VarAssignment]) -> Result<Vec<VarResult>> {
        validate_assignments(list)?;
        let place = self.place(scope)?;
        let config = self.config()?;
        let entry = self.entry(&place)?;
        let is_noop = |entry: &Value, a: &VarAssignment| {
            entry["vars"]
                .get(a.key.as_str())
                .is_some_and(|v| a.same_as(v))
        };
        let results = |entry: &Value| -> Vec<VarResult> {
            list.iter()
                .map(|a| Service::var_result(&place, &a.key, a.json(), is_noop(entry, a)))
                .collect()
        };
        if list.iter().all(|a| is_noop(&entry, a)) {
            return Ok(results(&entry));
        }
        self.update_place(&place, |doc, path| {
            let root = doc.value().clone();
            let entry = yamledit::get(&root, path).cloned().unwrap_or(Value::Null);
            let changed: Vec<VarAssignment> = list
                .iter()
                .filter(|a| !is_noop(&entry, a))
                .cloned()
                .collect();
            let scopes = self.collision_scopes(&place, &config, &root, &entry);
            check_var_collisions(&changed, &scopes.iter().collect::<Vec<_>>())?;
            for a in &changed {
                set_var_on(doc, path, place.scope, place.file_kind(), a)?;
            }
            Ok(results(&entry))
        })
    }

    /// Removes a var; a missing key is a noop. Removing the last one removes `vars:`.
    pub fn unset_var(&self, scope: &Scope, key: &str) -> Result<VarResult> {
        let place = self.place(scope)?;
        if self.entry(&place)?["vars"].get(key).is_none() {
            return Ok(Service::var_result(
                &place,
                key,
                serde_json::Value::Null,
                true,
            ));
        }
        self.update_place(&place, |doc, path| {
            let block = yamledit::get(doc.value(), path).map_or(Value::Null, |e| e["vars"].clone());
            match block.as_mapping().map(|m| (m.len(), m.contains_key(key))) {
                Some((1, true)) => {
                    edit(doc.delete(path, "vars", &template(order_of(place.scope), "vars")))
                }
                Some((_, true)) => edit(doc.delete(&sub(path, "vars"), key, "")),
                _ => Ok(()),
            }
        })?;
        Ok(Service::var_result(
            &place,
            key,
            serde_json::Value::Null,
            false,
        ))
    }

    pub fn list_vars(&self, scope: &Scope) -> Result<VarsView> {
        let place = self.place(scope)?;
        let mut view = VarsView {
            scope: place.scope.into(),
            url: place.url.clone(),
            feature: place.feature.clone(),
            global: None,
            feature_vars: None,
            pr_vars: None,
            effective_global: None,
            effective_feature: None,
            effective_pr: None,
            sources: None,
            vars: None,
        };
        if place.scope == "defaults" {
            view.vars = Some(var_map(&self.entry(&place)?["vars"]));
            return Ok(view);
        }
        let global = var_map(&self.config()?["vars"]);
        let mut sources: BTreeMap<String, String> = global
            .keys()
            .map(|k| (k.clone(), "global".into()))
            .collect();
        view.effective_global = Some(global.clone());
        view.global = Some(global.clone());
        let mut effective = global;
        if place.scope != "global" {
            let tr = self.tracking()?;
            let fi = feature_index(&tr, &place.feature)
                .ok_or_else(|| feature_not_found(&place.feature, &tr))?;
            let feature = var_map(&features_of(&tr)[fi]["vars"]);
            sources.extend(feature.keys().map(|k| (k.clone(), "feature".into())));
            effective.extend(feature.clone());
            view.feature_vars = Some(feature);
            view.effective_feature = Some(effective.clone());
        }
        if place.scope == "pr" {
            let pr = var_map(&self.entry(&place)?["vars"]);
            sources.extend(pr.keys().map(|k| (k.clone(), "pr".into())));
            effective.extend(pr.clone());
            view.pr_vars = Some(pr);
            view.effective_pr = Some(effective);
        }
        view.sources = Some(sources);
        Ok(view)
    }
}
