//! Path helpers that match Go `filepath` for the paths the CLI builds.

use std::path::{Component, Path, PathBuf};

/// Go `filepath.Clean` for the paths here: drops `.` and resolves `..` lexically.
pub fn clean(p: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for c in p.components() {
        match c {
            Component::CurDir => {}
            Component::ParentDir => {
                if !out.pop() && !p.is_absolute() {
                    out.push("..");
                }
            }
            other => out.push(other.as_os_str()),
        }
    }
    if out.as_os_str().is_empty() {
        out.push(".");
    }
    out
}

/// `cwd`-relative unless already absolute (Go `filepath.IsAbs` + `filepath.Join`).
pub fn under_cwd(cwd: &Path, raw: &str) -> PathBuf {
    let p = Path::new(raw);
    if p.is_absolute() {
        clean(p)
    } else {
        clean(&cwd.join(p))
    }
}
