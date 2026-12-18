//! The foreground poll loop with signal wiring (Go `internal/daemoncmd`). Shared by the
//! `prm-daemon run` binary and `prm daemon run`.

use crate::daemon::Loop;
use prm_core::Gh;
use prm_core::hooks::SystemNotify;
use signal_hook::consts::{SIGINT, SIGTERM, SIGUSR1};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, mpsc};

/// SIGTERM and SIGINT set `stop` and wake the loop. SIGUSR1 wakes it for one poll (a full channel coalesces).
fn install_signals(stop: Arc<AtomicBool>, wake: mpsc::SyncSender<()>) -> Result<(), String> {
    let mut signals = signal_hook::iterator::Signals::new([SIGTERM, SIGINT, SIGUSR1])
        .map_err(|e| format!("install signal handlers: {e}"))?;
    std::thread::spawn(move || {
        for sig in signals.forever() {
            if sig != SIGUSR1 {
                stop.store(true, Ordering::SeqCst);
            }
            let _ = wake.try_send(());
        }
    });
    Ok(())
}

/// Runs the poll loop until SIGTERM or SIGINT. Log lines go to stderr.
pub fn run(dir: PathBuf) -> Result<(), String> {
    let (wake_tx, wake_rx) = mpsc::sync_channel(1);
    let stop = Arc::new(AtomicBool::new(false));
    install_signals(stop.clone(), wake_tx)?;
    let notify_dir = dir.clone();
    let mut daemon = Loop {
        dir,
        gh: Gh::default(),
        notify: Box::new(move || {
            Box::new(SystemNotify {
                dir: notify_dir.clone(),
            })
        }),
        log: Box::new(std::io::stderr()),
        stop,
        wake: wake_rx,
    };
    daemon.run()
}
