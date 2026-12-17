//! Snooze: `snoozed_until` on a PR, and the duration parser behind `--for`.

use super::pr::{PrRef, PrResult};
use super::*;
use chrono::Duration as Span;

impl Service {
    pub fn snooze_for(&self, r: &PrRef, d: Span) -> Result<PrResult> {
        if d <= Span::zero() {
            return Err(Error::usage(
                "invalid_duration",
                format!(
                    "invalid snooze duration {}s: must be positive",
                    d.num_seconds()
                ),
                "Use e.g. --for 24h",
            ));
        }
        self.snooze_until(r, self.now() + d)
    }

    pub fn snooze_until(&self, r: &PrRef, until: DateTime<Utc>) -> Result<PrResult> {
        let pr = self.resolve(r)?;
        if pr
            .snoozed_until
            .is_some_and(|t| t.0.timestamp() == until.timestamp())
        {
            return Ok(PrResult { pr, noop: true });
        }
        if until.timestamp() <= self.now().timestamp() {
            return Err(Error::usage(
                "invalid_snooze",
                format!(
                    "snooze until {} is not in the future",
                    until.to_rfc3339_opts(SecondsFormat::Secs, true)
                ),
                "Pick a future time, or use --for <duration>",
            ));
        }
        self.set_pr_field(&pr, "snoozed_until", Some(timestamp(until)))
    }

    pub fn unsnooze(&self, r: &PrRef) -> Result<PrResult> {
        let pr = self.resolve(r)?;
        if pr.snoozed_until.is_none() {
            return Ok(PrResult { pr, noop: true });
        }
        self.set_pr_field(&pr, "snoozed_until", None)
    }
}

/// Parses a snooze duration: `<int><w|d|h|m>` groups, e.g. `30m`, `2d`, `1h30m`.
pub fn parse_snooze_duration(input: &str) -> std::result::Result<Span, String> {
    let shape = || format!("invalid duration {input:?}: want e.g. 30m, 24h, 2d, 1w or 1h30m");
    let mut rest = input.trim();
    if rest.is_empty() {
        return Err(shape());
    }
    let mut seen = Vec::new();
    let mut total = 0i64;
    while !rest.is_empty() {
        let digits = rest.bytes().take_while(u8::is_ascii_digit).count();
        if digits == 0 {
            return Err(shape());
        }
        let amount = &rest[..digits];
        let Some(n) = amount
            .parse::<i64>()
            .ok()
            .filter(|n| (1..=1_000_000).contains(n))
        else {
            return Err(format!(
                "invalid duration {input:?}: {amount:?} is not a positive amount"
            ));
        };
        let Some(unit) = rest[digits..].chars().next() else {
            return Err(format!(
                "invalid duration {input:?}: missing unit after {amount:?} (w, d, h or m)"
            ));
        };
        let secs = match unit {
            'w' => 7 * 86400,
            'd' => 86400,
            'h' => 3600,
            'm' => 60,
            _ => {
                return Err(format!(
                    "invalid duration {input:?}: unknown unit {:?} (want w, d, h or m)",
                    unit.to_string()
                ));
            }
        };
        if seen.contains(&unit) {
            return Err(format!(
                "invalid duration {input:?}: unit {:?} given more than once",
                unit.to_string()
            ));
        }
        seen.push(unit);
        total += n * secs;
        rest = &rest[digits + 1..];
    }
    Span::try_seconds(total)
        .ok_or_else(|| format!("invalid duration {input:?}: duration too large"))
}
