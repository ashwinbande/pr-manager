mod app;

use chrono::Utc;
use ratatui::{
    DefaultTerminal,
    crossterm::{
        cursor,
        event::{
            self, DisableBracketedPaste, DisableMouseCapture, EnableBracketedPaste,
            EnableMouseCapture, Event, KeyCode, KeyEventKind, KeyModifiers,
        },
        execute,
    },
};
use std::{
    io,
    path::PathBuf,
    process::ExitCode,
    time::{Duration, Instant},
};

fn main() -> ExitCode {
    let mut args = std::env::args_os().skip(1);
    let dir = match (args.next(), args.next(), args.next()) {
        (None, ..) => prm_core::default_config_dir(),
        (Some(flag), Some(dir), None) if flag == "--config-dir" => PathBuf::from(dir),
        _ => {
            eprintln!("usage: prm-tui [--config-dir <path>]");
            return ExitCode::from(2);
        }
    };
    // init also installs a panic hook that restores the terminal.
    let result = match ratatui::try_init() {
        Ok(mut terminal) => {
            // With panic=abort no Drop runs, and ratatui's hook does not unhide the cursor.
            let hook = std::panic::take_hook();
            std::panic::set_hook(Box::new(move |info| {
                let _ = execute!(
                    io::stdout(),
                    DisableMouseCapture,
                    DisableBracketedPaste,
                    cursor::Show
                );
                hook(info);
            }));
            // The one place the real `gh` is configured: binary startup.
            let mut svc = prm_core::Service::new(dir.clone());
            svc.gh = Some(prm_core::Gh::default());
            let mut app = app::App::new(dir);
            app.set_fetcher(std::sync::Arc::new(app::ServiceFetcher(svc)));
            execute!(io::stdout(), EnableMouseCapture, EnableBracketedPaste)
                .and_then(|()| run(&mut terminal, app))
        }
        Err(e) => Err(e),
    };
    let _ = execute!(io::stdout(), DisableMouseCapture, DisableBracketedPaste);
    ratatui::restore();
    match result {
        Ok(()) => ExitCode::SUCCESS,
        Err(e) => {
            eprintln!("prm-tui: {e}");
            ExitCode::FAILURE
        }
    }
}

fn run(terminal: &mut DefaultTerminal, mut app: app::App) -> io::Result<()> {
    const STAT: Duration = Duration::from_millis(500);
    app.reload(Utc::now());
    let (mut next_stat, mut next_minute) = (Instant::now() + STAT, Instant::now());
    let mut next_step = Instant::now();
    let mut dirty = true;
    loop {
        if app.animating() && Instant::now() >= next_step {
            // A marquee step: redraw. Not every pass, so a 30 ms fetch loop does not redraw at 30 ms.
            next_step = Instant::now() + app::MARQUEE_STEP;
            dirty = true;
        }
        if Instant::now() >= next_minute {
            // A full reload: staleness is computed by `load`, and ages and Ping move.
            app.reload(Utc::now());
            next_minute = Instant::now() + Duration::from_secs(60);
            dirty = true;
        }
        if Instant::now() >= next_stat {
            if app.files_changed() {
                app.reload(Utc::now());
                dirty = true;
            }
            next_stat = Instant::now() + STAT;
        }
        if app.pump() {
            dirty = true;
        }
        if dirty {
            terminal.draw(|f| app.draw(f, Utc::now()))?;
            dirty = false;
        }
        let mut wait = if app.pending_fetch() {
            Duration::from_millis(30)
        } else {
            next_stat.saturating_duration_since(Instant::now())
        };
        if app.animating() {
            wait = wait.min(next_step.saturating_duration_since(Instant::now()));
        }
        if event::poll(wait)? {
            match event::read()? {
                Event::Key(k) if k.kind == KeyEventKind::Press => {
                    let ctrl_c =
                        k.code == KeyCode::Char('c') && k.modifiers.contains(KeyModifiers::CONTROL);
                    if ctrl_c {
                        return Ok(());
                    }
                    if app.key_mods(k.code, k.modifiers) || app.quit {
                        return Ok(());
                    }
                    dirty = true;
                }
                Event::Paste(text) => {
                    app.paste(&text);
                    dirty = true;
                }
                Event::Mouse(m) => {
                    let outcome = app.mouse(m);
                    if outcome.quit {
                        return Ok(());
                    }
                    dirty |= outcome.redraw;
                }
                Event::Resize(..) => dirty = true,
                _ => {}
            }
        }
    }
}
