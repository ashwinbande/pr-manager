//! Lockfile + atomic write, the same protocol as Go's `internal/store`
//! (lock.go, atomic.go): both apps and the Go daemon share these files.

use super::{Error, Result};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant, SystemTime};

const POLL: Duration = Duration::from_millis(25);
/// A lockfile is briefly empty between its creation and the PID write.
const UNPARSEABLE_GRACE: Duration = Duration::from_secs(2);

pub struct FileLock {
    path: PathBuf,
    token: String,
}

pub fn acquire(target: &Path, timeout: Duration) -> Result<FileLock> {
    if let Some(dir) = target.parent() {
        std::fs::create_dir_all(dir)
            .map_err(|e| Error::store(format!("create lock dir for {}: {e}", target.display())))?;
    }
    let path = suffixed(target, ".lock");
    let deadline = Instant::now() + timeout;
    let token = random_token();
    loop {
        match std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&path)
        {
            Ok(mut f) => {
                let content = format!(
                    "pid: {}\ntimestamp: {}\ntoken: {token}\n",
                    std::process::id(),
                    chrono::Utc::now().to_rfc3339_opts(chrono::SecondsFormat::Secs, true)
                );
                if let Err(e) = f.write_all(content.as_bytes()).and_then(|()| f.sync_all()) {
                    let _ = std::fs::remove_file(&path);
                    return Err(Error::store(format!("write lock {}: {e}", path.display())));
                }
                return Ok(FileLock { path, token });
            }
            Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => {}
            Err(e) => return Err(Error::store(format!("create lock {}: {e}", path.display()))),
        }
        let held =
            std::fs::metadata(&path).and_then(|m| Ok((m.modified()?, std::fs::read(&path)?)));
        let mut holder = None;
        match held {
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => continue,
            Err(_) => {}
            Ok((modified, content)) => {
                holder = parse_pid(&content);
                let abandoned = match holder {
                    Some(pid) => !pid_alive(pid),
                    None => SystemTime::now()
                        .duration_since(modified)
                        .is_ok_and(|age| age >= UNPARSEABLE_GRACE),
                };
                // Break only if the bytes are still the ones we judged.
                if abandoned
                    && std::fs::read(&path).is_ok_and(|now| now == content)
                    && std::fs::remove_file(&path).is_ok()
                {
                    continue;
                }
            }
        }
        let now = Instant::now();
        if now >= deadline {
            let who = holder.map_or("an unknown holder".into(), |p| format!("pid {p}"));
            return Err(Error::store(format!(
                "timed out waiting for lock: {} held by {who} after {timeout:?}",
                path.display()
            )));
        }
        std::thread::sleep(POLL.min(deadline - now));
    }
}

impl Drop for FileLock {
    fn drop(&mut self) {
        let ours = std::fs::read(&self.path)
            .is_ok_and(|d| field(&d, "token").is_some_and(|t| t == self.token));
        if ours {
            let _ = std::fs::remove_file(&self.path);
        }
    }
}

fn field(data: &[u8], name: &str) -> Option<String> {
    String::from_utf8_lossy(data).lines().find_map(|l| {
        Some(
            l.trim()
                .strip_prefix(name)?
                .strip_prefix(':')?
                .trim()
                .to_string(),
        )
    })
}

fn parse_pid(data: &[u8]) -> Option<i32> {
    let text = match field(data, "pid") {
        Some(v) => v,
        None => String::from_utf8_lossy(data)
            .split_whitespace()
            .next()?
            .to_string(),
    };
    text.parse().ok().filter(|p| *p > 0)
}

/// Go `store.PIDAlive`: a signal-0 probe; EPERM also means alive.
pub fn pid_alive(pid: i32) -> bool {
    // SAFETY: signal 0 only checks that the process exists.
    let rc = unsafe { libc::kill(pid, 0) };
    rc == 0 || std::io::Error::last_os_error().raw_os_error() == Some(libc::EPERM)
}

fn random_token() -> String {
    format!("{:016x}", super::random_u64())
}

fn suffixed(path: &Path, suffix: &str) -> PathBuf {
    let mut p = path.as_os_str().to_os_string();
    p.push(suffix);
    p.into()
}

/// Temp file in the same directory, fsync, rename. An existing file keeps its mode.
pub fn write_atomic(path: &Path, data: &[u8]) -> Result<()> {
    use std::os::unix::fs::PermissionsExt;
    let dir = path.parent().unwrap_or(Path::new("."));
    let fail = |e: std::io::Error| Error::store(format!("write {}: {e}", path.display()));
    std::fs::create_dir_all(dir).map_err(fail)?;
    let mode = std::fs::metadata(path).map_or(0o644, |m| m.permissions().mode() & 0o777);
    let name = path.file_name().unwrap_or_default().to_string_lossy();
    let tmp = dir.join(format!(".{name}.tmp-{}", random_token()));
    let written = (|| {
        let mut f = std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .open(&tmp)?;
        f.write_all(data)?;
        f.set_permissions(std::fs::Permissions::from_mode(mode))?;
        f.sync_all()?;
        std::fs::rename(&tmp, path)
    })();
    if let Err(e) = written {
        let _ = std::fs::remove_file(&tmp);
        return Err(fail(e));
    }
    if let Ok(d) = std::fs::File::open(dir) {
        let _ = d.sync_all();
    }
    Ok(())
}
