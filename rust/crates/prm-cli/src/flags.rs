//! Flag parsing, ported from Go `cli.go` (`splitGlobalFlags`, `parseCmdFlags`)
//! and `vars_cmd.go` (`extractVarFlags`). Error strings match Go.

use crate::cli::Globals;
use std::collections::BTreeMap;
use std::path::PathBuf;

/// Global flags apply anywhere on the line. The rest is returned in order.
pub fn split_globals(args: &[String]) -> (Globals, Result<Vec<String>, String>) {
    let mut g = Globals::default();
    let mut rest = Vec::new();
    let mut i = 0;
    while i < args.len() {
        let arg = args[i].as_str();
        let err = "--config-dir requires a path value";
        match arg {
            "--config-dir" => match args.get(i + 1) {
                Some(v) => {
                    g.config_dir = Some(PathBuf::from(v));
                    i += 1;
                }
                None => return (g, Err(err.into())),
            },
            _ if arg.starts_with("--config-dir=") => {
                let v = &arg["--config-dir=".len()..];
                if v.is_empty() {
                    return (g, Err(err.into()));
                }
                g.config_dir = Some(PathBuf::from(v));
            }
            "--json" => g.json = true,
            "--yes" => g.yes = true,
            "--override-stack" => g.override_stack = true,
            _ => rest.push(args[i].clone()),
        }
        i += 1;
    }
    (g, Ok(rest))
}

/// The flags one command accepts. `values` maps a name to "multi" (it takes
/// the following non-flag arguments too, and may repeat).
pub struct Spec<'a> {
    pub values: &'a [(&'a str, bool)],
    pub bools: &'a [&'a str],
}

/// Parsed command line. A value flag is present iff its key is in `values`.
#[derive(Debug, Default)]
pub struct Parsed {
    pub positional: Vec<String>,
    pub values: BTreeMap<String, Vec<String>>,
    pub bools: BTreeMap<String, bool>,
}

impl Parsed {
    /// First value of a flag, or "" (Go `singleValue`).
    pub fn single(&self, name: &str) -> &str {
        self.values
            .get(name)
            .and_then(|v| v.first())
            .map_or("", String::as_str)
    }

    pub fn has(&self, name: &str) -> bool {
        self.values.contains_key(name)
    }

    pub fn flag(&self, name: &str) -> bool {
        self.bools.get(name).copied().unwrap_or(false)
    }
}

/// Go `strconv.ParseBool` accepted spellings.
fn parse_bool(s: &str) -> Option<bool> {
    match s {
        "1" | "t" | "T" | "TRUE" | "true" | "True" => Some(true),
        "0" | "f" | "F" | "FALSE" | "false" | "False" => Some(false),
        _ => None,
    }
}

pub fn parse(args: &[String], spec: &Spec) -> Result<Parsed, String> {
    let mut out = Parsed::default();
    let mut i = 0;
    while i < args.len() {
        let arg = &args[i];
        if !arg.starts_with("--") {
            out.positional.push(arg.clone());
            i += 1;
            continue;
        }
        let body = &arg[2..];
        let (name, inline) = match body.split_once('=') {
            Some((n, v)) => (n, Some(v)),
            None => (body, None),
        };
        if spec.bools.contains(&name) {
            let value = match inline {
                Some(v) => parse_bool(v)
                    .ok_or_else(|| format!("flag --{name}: invalid boolean value {v:?}"))?,
                None => true,
            };
            out.bools.insert(name.to_string(), value);
            i += 1;
            continue;
        }
        let Some(&(_, multi)) = spec.values.iter().find(|(n, _)| *n == name) else {
            return Err(format!("unknown flag --{name}"));
        };
        if !multi && out.values.get(name).is_some_and(|v| !v.is_empty()) {
            return Err(format!("flag --{name} given more than once"));
        }
        if let Some(v) = inline {
            out.values.entry(name.into()).or_default().push(v.into());
            i += 1;
            continue;
        }
        let Some(first) = args.get(i + 1) else {
            return Err(format!("flag --{name} requires a value"));
        };
        let entry = out.values.entry(name.into()).or_default();
        entry.push(first.clone());
        i += 2;
        if multi {
            while i < args.len() && !args[i].starts_with("--") {
                entry.push(args[i].clone());
                i += 1;
            }
        }
    }
    Ok(out)
}

/// Pulls out repeatable `--var` / `--as-list` (both `--f v` and `--f=v`).
/// Returns the rest and `(raw k=v, as_list)` pairs in order.
/// `(raw k=v, as_list)` pairs from `--var`, in order.
pub type VarFlags = Vec<(String, bool)>;

pub fn extract_var_flags(args: &[String]) -> Result<(Vec<String>, VarFlags), String> {
    let mut rest = Vec::new();
    let mut inputs = Vec::new();
    let mut i = 0;
    while i < args.len() {
        let arg = &args[i];
        let (name, inline) = match arg.strip_prefix("--").and_then(|_| arg.split_once('=')) {
            Some((n, v)) => (n, Some(v.to_string())),
            None => (arg.as_str(), None),
        };
        if name == "--var" || name == "--as-list" {
            let raw = match inline {
                Some(v) => v,
                None => {
                    let Some(v) = args.get(i + 1) else {
                        return Err(format!("flag {name} requires a k=v value"));
                    };
                    i += 1;
                    v.clone()
                }
            };
            inputs.push((raw, name == "--as-list"));
        } else {
            rest.push(arg.clone());
        }
        i += 1;
    }
    Ok((rest, inputs))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn argv(items: &[&str]) -> Vec<String> {
        items.iter().map(|s| s.to_string()).collect()
    }

    const SPEC: Spec = Spec {
        values: &[("repo", false), ("cron", false), ("hook", true)],
        bools: &["self-reviewed"],
    };

    #[test]
    fn parse_takes_positionals_values_and_bools() {
        let p = parse(
            &argv(&[
                "3",
                "--repo=acme/api",
                "--cron",
                "0 9 * * *",
                "--self-reviewed=false",
                "x",
            ]),
            &SPEC,
        )
        .unwrap();
        assert_eq!(p.positional, ["3", "x"]);
        assert_eq!(p.single("repo"), "acme/api");
        assert_eq!(p.single("cron"), "0 9 * * *");
        assert!(!p.flag("self-reviewed"));
        assert_eq!(p.single("missing"), "");
    }

    #[test]
    fn parse_keeps_every_value_of_a_repeatable_flag() {
        let p = parse(&argv(&["--hook", "a", "--hook", "b"]), &SPEC).unwrap();
        assert_eq!(p.values["hook"], ["a", "b"]);
    }

    #[test]
    fn parse_reports_go_messages() {
        let err = |a: &[&str]| parse(&argv(a), &SPEC).err().unwrap();
        assert_eq!(err(&["--nope"]), "unknown flag --nope");
        assert_eq!(
            err(&["--repo", "a", "--repo", "b"]),
            "flag --repo given more than once"
        );
        assert_eq!(err(&["--repo"]), "flag --repo requires a value");
        assert_eq!(
            err(&["--self-reviewed=maybe"]),
            "flag --self-reviewed: invalid boolean value \"maybe\""
        );
    }

    #[test]
    fn split_globals_strips_config_dir_and_json_anywhere() {
        let (g, rest) = split_globals(&argv(&["pr", "--json", "list", "--config-dir", "/tmp/x"]));
        assert!(g.json);
        assert_eq!(
            g.config_dir.as_deref(),
            Some(std::path::Path::new("/tmp/x"))
        );
        assert_eq!(rest.unwrap(), ["pr", "list"]);
    }

    #[test]
    fn extract_var_flags_pairs_raw_values_with_as_list() {
        let (rest, vars) =
            extract_var_flags(&argv(&["3", "--var", "k=v", "--as-list=owners=a,b", "9"])).unwrap();
        assert_eq!(rest, ["3", "9"]);
        assert_eq!(
            vars,
            [("k=v".to_string(), false), ("owners=a,b".to_string(), true)]
        );
    }

    #[test]
    fn extract_var_flags_needs_a_value() {
        let err = extract_var_flags(&argv(&["--var"])).err().unwrap();
        assert_eq!(err, "flag --var requires a k=v value");
    }
}
