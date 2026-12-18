//! The poll daemon as a library (Go `internal/poll` and the per-cycle part of
//! `internal/daemon`). `cycle::poll_once` runs one complete poll cycle against a
//! config dir with an injected `gh` program and notifier. `daemon` is the loop,
//! `pidfile` the single-instance lock, `plist` and `manager` the launchd side.
//! Signals and argv live in the `prm-daemon` binary.

pub mod config;
pub mod cycle;
pub mod daemon;
pub mod drain;
pub mod features;
pub mod foreground;
pub mod manager;
pub mod pidfile;
pub mod plist;
pub mod poll;
pub mod review;
pub mod schedule;
pub mod snapshot;
pub mod state;
pub mod tolerant;

pub use cycle::{Cycle, Deps, poll_once};
pub use state::State;
