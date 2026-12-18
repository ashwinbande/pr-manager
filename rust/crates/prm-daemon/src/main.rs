//! `prm-daemon`: the poll daemon process (Go `pr-manager-daemon`) and its launchd
//! commands. `run` is the foreground loop (SIGTERM/SIGINT stop it, SIGUSR1 polls now).
//! The other commands manage the launchd job.
//!
//! Exit codes: 0 success, 1 a launchd or status command failed, 2 usage or startup failure.

use prm_core::default_config_dir;
use prm_daemon::manager::{Manager, SystemLaunchctl, config_environment};
use prm_daemon::plist;
use std::path::PathBuf;
use std::process::ExitCode;

const USAGE: &str = "Usage: prm-daemon [daemon] <command> [--config-dir <path>]

Commands:
  run        Run the foreground poll loop (default). SIGTERM/SIGINT exit 0. SIGUSR1 polls now.
  install    Write the launchd plist and load it (launchctl bootstrap).
  uninstall  Boot the service out and remove the plist.
  restart    Kickstart the loaded service (launchctl kickstart -k).
  status     Show the plist, pid and poll state.
  poll       Send SIGUSR1 to the running daemon (poll now).
";

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match parse(&args) {
        Ok(Parsed::Help) => {
            print!("{USAGE}");
            ExitCode::SUCCESS
        }
        Ok(Parsed::Version) => {
            println!("pr-manager-daemon {}", env!("CARGO_PKG_VERSION"));
            ExitCode::SUCCESS
        }
        Ok(Parsed::Run(dir)) => match prm_daemon::foreground::run(dir) {
            Ok(()) => {
                println!("daemon stopped");
                ExitCode::SUCCESS
            }
            Err(e) => {
                eprintln!("prm-daemon: {e}");
                ExitCode::from(2)
            }
        },
        Ok(Parsed::Manage(cmd, dir)) => match manage(cmd, dir) {
            Ok(text) => {
                print!("{text}");
                ExitCode::SUCCESS
            }
            Err(e) => {
                eprintln!("prm-daemon: {e}");
                ExitCode::from(1)
            }
        },
        Err(e) => {
            eprintln!("prm-daemon: {e}");
            ExitCode::from(2)
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Command {
    Install,
    Uninstall,
    Restart,
    Status,
    Poll,
}

#[derive(Debug, PartialEq, Eq)]
enum Parsed {
    Help,
    Version,
    Run(PathBuf),
    Manage(Command, PathBuf),
}

fn parse(args: &[String]) -> Result<Parsed, String> {
    if matches!(args, [only] if only == "--version" || only == "version") {
        return Ok(Parsed::Version);
    }
    let mut dir = None;
    let mut words = Vec::new();
    let mut help = false;
    let mut it = args.iter();
    while let Some(arg) = it.next() {
        match arg.as_str() {
            "--config-dir" => {
                let v = it
                    .next()
                    .ok_or("usage error: --config-dir requires a path value")?;
                dir = Some(PathBuf::from(v));
            }
            s if s.starts_with("--config-dir=") => {
                let v = &s["--config-dir=".len()..];
                if v.is_empty() {
                    return Err("usage error: --config-dir requires a path value".into());
                }
                dir = Some(PathBuf::from(v));
            }
            "--help" | "-h" | "help" => help = true,
            other => words.push(other.to_string()),
        }
    }
    if help {
        return Ok(Parsed::Help);
    }
    if words.len() > 1 && words[0] == "daemon" {
        words.remove(0);
    }
    let dir = dir.unwrap_or_else(default_config_dir);
    let cmd = match words.as_slice() {
        [] => return Ok(Parsed::Run(dir)),
        [w] => w.as_str(),
        other => {
            return Err(format!(
                "usage error: unexpected argument {:?}",
                other.join(" ")
            ));
        }
    };
    let managed = match cmd {
        "run" => return Ok(Parsed::Run(dir)),
        "install" => Command::Install,
        "uninstall" => Command::Uninstall,
        "restart" => Command::Restart,
        "status" => Command::Status,
        "poll" => Command::Poll,
        other => return Err(format!("usage error: unknown command {other:?}")),
    };
    Ok(Parsed::Manage(managed, dir))
}

/// Runs a launchd or status command and returns its stdout text.
fn manage(cmd: Command, dir: PathBuf) -> Result<String, String> {
    let home = std::env::home_dir().ok_or("cannot find the home directory")?;
    let uid = unsafe { libc::getuid() };
    let captured_path = std::env::var("PATH").unwrap_or_default();
    let environment = config_environment(&dir);
    let launchctl = SystemLaunchctl;
    let m = Manager {
        config_dir: dir.clone(),
        home,
        uid,
        binary: String::new(),
        captured_path,
        environment,
        launchctl: &launchctl,
    };
    match cmd {
        Command::Install => {
            let r = m.install()?;
            Ok(format!(
                "installed {}\nplist: {}\nbinary: {}\nprogram: {}\nPATH: {}\nloaded: yes\n",
                plist::LABEL,
                r.plist_path,
                r.binary_path,
                r.program_arguments.join(" "),
                r.plist_environment_path
            ))
        }
        Command::Uninstall => {
            let r = m.uninstall()?;
            let mut out = format!(
                "uninstalled {} (plist removed: {})\n",
                plist::LABEL,
                if r.plist_removed { "yes" } else { "no" }
            );
            if let Some(e) = r.bootout_error {
                out.push_str(&format!("bootout: {e}\n"));
            }
            Ok(out)
        }
        Command::Restart => {
            m.restart()?;
            Ok(format!("restarted {}\n", plist::LABEL))
        }
        Command::Status => {
            let s = m.status()?;
            let mut out = format!(
                "label: {}\nplist: {} (installed: {})\nconfig dir: {}\n",
                plist::LABEL,
                s.plist_path,
                if s.installed { "yes" } else { "no" },
                dir.display()
            );
            if !s.program_arguments.is_empty() {
                out.push_str(&format!("program: {}\n", s.program_arguments.join(" ")));
            }
            if !s.plist_error.is_empty() {
                out.push_str(&format!("plist error: {}\n", s.plist_error));
            }
            match s.pid_file_pid {
                Some(pid) => out.push_str(&format!(
                    "pid: {pid} (running: {})\n",
                    if s.running { "yes" } else { "no" }
                )),
                None => out.push_str("pid: none\n"),
            }
            if !s.pid_file_error.is_empty() {
                out.push_str(&format!("pid error: {}\n", s.pid_file_error));
            }
            out.push_str(&format!("poll interval: {}s\n", s.poll_interval_seconds));
            let last = s
                .last_poll_at
                .as_ref()
                .map(|t| t.0.to_rfc3339())
                .unwrap_or_else(|| "never".into());
            out.push_str(&format!("last poll: {last}\n"));
            if !s.poll_error.is_empty() {
                out.push_str(&format!("poll error: {}\n", s.poll_error));
            }
            out.push_str(&format!(
                "consecutive failures: {}\n",
                s.consecutive_poll_failures
            ));
            Ok(out)
        }
        Command::Poll => {
            let p = m.poll().map_err(|e| e.message)?;
            Ok(format!("signalled daemon pid {}; poll queued\n", p.pid))
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn args(list: &[&str]) -> Vec<String> {
        list.iter().map(|s| s.to_string()).collect()
    }

    #[test]
    fn run_forms_parse_and_bad_argv_is_a_usage_error() {
        let dir = PathBuf::from("/tmp/x");
        assert_eq!(
            parse(&args(&["--config-dir", "/tmp/x"])),
            Ok(Parsed::Run(dir.clone()))
        );
        assert_eq!(
            parse(&args(&["daemon", "run", "--config-dir=/tmp/x"])),
            Ok(Parsed::Run(dir.clone()))
        );
        assert_eq!(
            parse(&args(&["run", "--config-dir", "/tmp/x"])),
            Ok(Parsed::Run(dir))
        );
        assert_eq!(parse(&args(&["--help"])), Ok(Parsed::Help));
        assert_eq!(parse(&args(&["--version"])), Ok(Parsed::Version));
        assert_eq!(parse(&args(&["version"])), Ok(Parsed::Version));
        assert_eq!(
            parse(&args(&["daemon", "status", "--config-dir", "/tmp/x"])),
            Ok(Parsed::Manage(Command::Status, PathBuf::from("/tmp/x")))
        );
        assert!(parse(&args(&["bogus"])).is_err());
        assert!(parse(&args(&["--config-dir"])).is_err());
    }
}
