//! Port of Go `internal/cronparse` on robfig/cron v3: the 5-field parser,
//! `@` descriptors and `Next`. A named zone uses the IANA database
//! (`chrono-tz`). A blank or `Local` zone follows the input time's zone.

use chrono::{
    DateTime, Datelike, LocalResult, NaiveDate, NaiveDateTime, Offset, TimeDelta, TimeZone,
    Timelike,
};
use chrono_tz::Tz;

/// robfig's `starBit`: the field was written as `*` or `?`.
const STAR: u64 = 1 << 63;

struct Bounds {
    min: u32,
    max: u32,
    /// Lower-case names and the value of the first name.
    names: &'static [&'static str],
    name_base: u32,
}

const MINUTE: Bounds = Bounds {
    min: 0,
    max: 59,
    names: &[],
    name_base: 0,
};
const HOUR: Bounds = Bounds {
    min: 0,
    max: 23,
    names: &[],
    name_base: 0,
};
const DOM: Bounds = Bounds {
    min: 1,
    max: 31,
    names: &[],
    name_base: 0,
};
const MONTH: Bounds = Bounds {
    min: 1,
    max: 12,
    names: &[
        "jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec",
    ],
    name_base: 1,
};
const DOW: Bounds = Bounds {
    min: 0,
    max: 6,
    names: &["sun", "mon", "tue", "wed", "thu", "fri", "sat"],
    name_base: 0,
};

/// A parsed schedule: one bit mask per field, plus the named zone if any.
#[derive(Debug, Clone)]
pub struct Schedule {
    minute: u64,
    hour: u64,
    dom: u64,
    month: u64,
    dow: u64,
    zone: Option<Tz>,
}

fn bits(min: u32, max: u32, step: u32) -> u64 {
    (min..=max)
        .step_by(step as usize)
        .fold(0, |acc, i| acc | 1 << i)
}

fn int_or_name(expr: &str, b: &Bounds) -> Result<u32, String> {
    if let Some(i) = b.names.iter().position(|n| n.eq_ignore_ascii_case(expr)) {
        return Ok(i as u32 + b.name_base);
    }
    expr.parse()
        .map_err(|_| format!("failed to parse int from {expr}"))
}

/// One comma-free item: `*`, `?`, `N`, `N-M`, each with an optional `/step`.
fn get_range(expr: &str, b: &Bounds) -> Result<u64, String> {
    let mut slashes = expr.split('/');
    let range = slashes.next().unwrap_or("");
    let step_text = slashes.next();
    if slashes.next().is_some() {
        return Err(format!("too many slashes: {expr}"));
    }
    let mut hyphens = range.split('-');
    let low = hyphens.next().unwrap_or("");
    let high = hyphens.next();
    if hyphens.next().is_some() {
        return Err(format!("too many hyphens: {expr}"));
    }
    let mut extra = 0;
    let (start, mut end);
    if low == "*" || low == "?" {
        start = b.min;
        end = b.max;
        extra = STAR;
    } else {
        start = int_or_name(low, b)?;
        end = match high {
            Some(h) => int_or_name(h, b)?,
            None => start,
        };
    }
    let mut step = 1;
    if let Some(s) = step_text {
        step = s
            .parse()
            .map_err(|_| format!("failed to parse int from {s}"))?;
        // `N/step` means `N-max/step`; a stepped range drops the star bit.
        if high.is_none() {
            end = b.max;
        }
        if step > 1 {
            extra = 0;
        }
    }
    if start < b.min {
        return Err(format!(
            "beginning of range ({start}) below minimum ({}): {expr}",
            b.min
        ));
    }
    if end > b.max {
        return Err(format!(
            "end of range ({end}) above maximum ({}): {expr}",
            b.max
        ));
    }
    if start > end {
        return Err(format!(
            "beginning of range ({start}) beyond end of range ({end}): {expr}"
        ));
    }
    if step == 0 {
        return Err(format!("step of range should be a positive number: {expr}"));
    }
    Ok(bits(start, end, step) | extra)
}

/// Empty items between commas are skipped, as robfig's `FieldsFunc` does.
fn get_field(field: &str, b: &Bounds) -> Result<u64, String> {
    field
        .split(',')
        .filter(|r| !r.is_empty())
        .try_fold(0, |acc, r| Ok(acc | get_range(r, b)?))
}

fn from_fields(fields: &str, zone: Option<Tz>) -> Result<Schedule, String> {
    let parts: Vec<&str> = fields.split_whitespace().collect();
    if parts.len() != 5 {
        return Err(format!(
            "expected exactly 5 fields, found {}: [{}]",
            parts.len(),
            parts.join(" ")
        ));
    }
    Ok(Schedule {
        minute: get_field(parts[0], &MINUTE)?,
        hour: get_field(parts[1], &HOUR)?,
        dom: get_field(parts[2], &DOM)?,
        month: get_field(parts[3], &MONTH)?,
        dow: get_field(parts[4], &DOW)?,
        zone,
    })
}

/// Parses a schedule. `tz` is trimmed; a non-blank zone is validated.
/// Embedded `CRON_TZ=`/`TZ=` prefixes and `@every` are rejected.
pub fn parse(expr: &str, tz: &str) -> Result<Schedule, String> {
    let expr = expr.trim();
    let first = expr.split([' ', '\t']).next().unwrap_or("");
    if first.starts_with("CRON_TZ=") || first.starts_with("TZ=") {
        return Err("cronparse: embedded CRON_TZ/TZ not allowed (use timezone field)".into());
    }
    if first == "@every" {
        return Err(format!(
            "cronparse: @every schedules are not allowed: {expr:?}"
        ));
    }
    let tz = tz.trim();
    let zone =
        match tz {
            "" | "Local" => None,
            _ => Some(tz.parse::<Tz>().map_err(|_| {
                format!("cronparse: invalid timezone {tz:?}: unknown time zone {tz}")
            })?),
        };
    if expr.starts_with('@') {
        let fields = match expr {
            "@yearly" | "@annually" => "0 0 1 1 *",
            "@monthly" => "0 0 1 * *",
            "@weekly" => "0 0 * * 0",
            "@daily" | "@midnight" => "0 0 * * *",
            "@hourly" => "0 * * * *",
            _ => return Err(format!("unrecognized descriptor: {expr}")),
        };
        return from_fields(fields, zone);
    }
    from_fields(expr, zone)
}

/// Go's `time.Date` for a wall-clock time: an ambiguous time takes the
/// earlier instant, and a skipped time is pushed forward by the offset
/// rule of Go's `Date`.
fn wall<Z: TimeZone>(tz: &Z, naive: NaiveDateTime) -> DateTime<Z> {
    match tz.from_local_datetime(&naive) {
        LocalResult::Single(t) => t,
        LocalResult::Ambiguous(earliest, _) => earliest,
        LocalResult::None => {
            let off1 = tz.offset_from_utc_datetime(&naive).fix();
            let guess = naive - TimeDelta::seconds(i64::from(off1.local_minus_utc()));
            let off2 = tz.offset_from_utc_datetime(&guess).fix();
            tz.from_utc_datetime(&(naive - TimeDelta::seconds(i64::from(off2.local_minus_utc()))))
        }
    }
}

/// Go's `AddDate`: calendar months and days, keeping the wall-clock time.
fn add_date<Z: TimeZone>(t: &DateTime<Z>, months: i32, days: i64) -> DateTime<Z> {
    let naive = t.naive_local();
    let m = naive.year() * 12 + naive.month0() as i32 + months;
    let first = NaiveDate::from_ymd_opt(m.div_euclid(12), m.rem_euclid(12) as u32 + 1, 1)
        .expect("valid month");
    let date = first + TimeDelta::days(i64::from(naive.day()) - 1 + days);
    wall(&t.timezone(), date.and_time(naive.time()))
}

fn at_midnight<Z: TimeZone>(t: &DateTime<Z>) -> DateTime<Z> {
    wall(
        &t.timezone(),
        t.date_naive().and_hms_opt(0, 0, 0).expect("midnight"),
    )
}

impl Schedule {
    /// The first firing strictly after `from`, in `from`'s zone unless a
    /// named zone is set. `None` when there is none within five years.
    pub fn next<Z: TimeZone>(&self, from: &DateTime<Z>) -> Option<DateTime<Z>> {
        match &self.zone {
            None => self.next_in(from.clone()),
            Some(z) => self
                .next_in(from.with_timezone(z))
                .map(|t| t.with_timezone(&from.timezone())),
        }
    }

    /// Port of robfig's `SpecSchedule.Next`. It keeps robfig's absolute
    /// `Add` steps, so DST gaps are skipped and fall-back repeats fire twice.
    fn next_in<Z: TimeZone>(&self, start: DateTime<Z>) -> Option<DateTime<Z>> {
        let tz = start.timezone();
        let nanos = i64::from(start.nanosecond());
        let mut t = start + TimeDelta::nanoseconds(1_000_000_000 - nanos);
        let mut added = false;
        let year_limit = t.year() + 5;
        'wrap: loop {
            if t.year() > year_limit {
                return None;
            }
            while self.month & (1 << t.month()) == 0 {
                if !added {
                    added = true;
                    t = wall(
                        &tz,
                        NaiveDate::from_ymd_opt(t.year(), t.month(), 1)?.and_hms_opt(0, 0, 0)?,
                    );
                }
                t = add_date(&t, 1, 0);
                if t.month() == 1 {
                    continue 'wrap;
                }
            }
            while !self.day_matches(&t) {
                if !added {
                    added = true;
                    t = at_midnight(&t);
                }
                t = add_date(&t, 0, 1);
                // A DST change at midnight moves the clock; pull back to the day's start.
                let h = t.hour();
                if h != 0 {
                    t = if h > 12 {
                        t + TimeDelta::hours(i64::from(24 - h))
                    } else {
                        t - TimeDelta::hours(i64::from(h))
                    };
                }
                if t.day() == 1 {
                    continue 'wrap;
                }
            }
            while self.hour & (1 << t.hour()) == 0 {
                if !added {
                    added = true;
                    t = wall(&tz, t.date_naive().and_hms_opt(t.hour(), 0, 0)?);
                }
                t += TimeDelta::hours(1);
                if t.hour() == 0 {
                    continue 'wrap;
                }
            }
            while self.minute & (1 << t.minute()) == 0 {
                if !added {
                    added = true;
                    t -= TimeDelta::seconds(i64::from(t.second()));
                }
                t += TimeDelta::minutes(1);
                if t.minute() == 0 {
                    continue 'wrap;
                }
            }
            // Robfig's seconds field is always {0} here; a non-zero second must roll to :00.
            while t.second() != 0 {
                t += TimeDelta::seconds(1);
                if t.second() == 0 {
                    continue 'wrap;
                }
            }
            return Some(t);
        }
    }

    /// Robfig's `dayMatches`: AND when either day field has the star bit, else OR.
    fn day_matches<Z: TimeZone>(&self, t: &DateTime<Z>) -> bool {
        let dom = self.dom & (1 << t.day()) != 0;
        let dow = self.dow & (1 << t.weekday().num_days_from_sunday()) != 0;
        if self.dom & STAR != 0 || self.dow & STAR != 0 {
            dom && dow
        } else {
            dom || dow
        }
    }
}

/// The next slot strictly after `max(now, last)`, so a last slot in the
/// future (clock skew) moves the search forward. Errors on a bad
/// expression or when no slot exists within five years.
pub fn next_due<Z: TimeZone>(
    expr: &str,
    tz: &str,
    last: Option<&DateTime<Z>>,
    now: &DateTime<Z>,
) -> Result<DateTime<Z>, String> {
    let sched = parse(expr, tz)?;
    let from = match last {
        Some(l) if l > now => l,
        _ => now,
    };
    sched
        .next(from)
        .ok_or_else(|| format!("cronparse: no next slot for {expr:?} within search window"))
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::{FixedOffset, Local, Utc};

    fn must_parse(expr: &str, tz: &str) -> Schedule {
        parse(expr, tz).unwrap_or_else(|e| panic!("parse({expr:?}, {tz:?}): {e}"))
    }

    fn zone(name: &str) -> Tz {
        name.parse().unwrap()
    }

    fn next_n<Z: TimeZone>(s: &Schedule, from: DateTime<Z>, n: usize) -> Vec<DateTime<Z>> {
        let mut out = Vec::new();
        let mut t = from;
        for _ in 0..n {
            t = s.next(&t).expect("firing");
            out.push(t.clone());
        }
        out
    }

    fn wall_str<Z: TimeZone>(t: &DateTime<Z>) -> String
    where
        Z::Offset: std::fmt::Display,
    {
        t.format("%Y-%m-%d %H:%M %a").to_string()
    }

    fn utc(y: i32, mo: u32, d: u32, h: u32, mi: u32) -> DateTime<Utc> {
        Utc.with_ymd_and_hms(y, mo, d, h, mi, 0).unwrap()
    }

    #[test]
    fn cron_tz_kolkata_weekday_0900() {
        // (a) Mon-Fri 09:00 IST from Sat 2026-01-03; Mon 09:00 IST = 03:30 UTC.
        let s = must_parse("0 9 * * 1-5", "Asia/Kolkata");
        let kol = zone("Asia/Kolkata");
        let got = next_n(&s, utc(2026, 1, 3, 0, 0), 3);
        let want = [
            "2026-01-05 09:00 Mon",
            "2026-01-06 09:00 Tue",
            "2026-01-07 09:00 Wed",
        ];
        for (g, w) in got.iter().zip(want) {
            assert_eq!(wall_str(&g.with_timezone(&kol)), w);
        }
        assert_eq!(got[0], utc(2026, 1, 5, 3, 30));
    }

    #[test]
    fn l_rejected() {
        assert!(parse("0 0 L * *", "").is_err());
    }

    #[test]
    fn hash_and_w_rejected() {
        for expr in ["0 9 * * 1#2", "0 9 15W * *"] {
            assert!(parse(expr, "").is_err(), "{expr}");
        }
    }

    #[test]
    fn every_rejected() {
        for expr in ["@every 30s", "@every 1h"] {
            assert!(parse(expr, "").is_err(), "{expr}");
            assert!(parse(expr, "Asia/Kolkata").is_err(), "{expr}");
        }
    }

    #[test]
    fn six_field_seconds_rejected() {
        assert!(parse("*/30 * * * * *", "").is_err());
    }

    #[test]
    fn descriptors_accepted() {
        let from = utc(2026, 1, 1, 12, 0);
        for (expr, want) in [
            ("@daily", "2026-01-02 00:00 Fri"),
            ("@midnight", "2026-01-02 00:00 Fri"),
            ("@weekly", "2026-01-04 00:00 Sun"),
        ] {
            let next = must_parse(expr, "").next(&from).unwrap();
            assert_eq!(wall_str(&next), want, "{expr}");
        }
    }

    #[test]
    fn dom_dow_or() {
        // (g) Both restricted: Fridays OR the 13th.
        let s = must_parse("0 0 13 * 5", "");
        let got = next_n(&s, utc(2026, 1, 1, 0, 0), 4);
        let want = [
            "2026-01-02 00:00 Fri",
            "2026-01-09 00:00 Fri",
            "2026-01-13 00:00 Tue",
            "2026-01-16 00:00 Fri",
        ];
        for (g, w) in got.iter().zip(want) {
            assert_eq!(wall_str(g), w);
        }
    }

    #[test]
    fn dst_spring_forward_slot_skipped() {
        // (h) 02:30 does not exist on 2026-03-08 in New York; the slot is skipped.
        let ny = zone("America/New_York");
        let s = must_parse("30 2 * * *", "America/New_York");
        let from = ny.with_ymd_and_hms(2026, 3, 7, 12, 0, 0).unwrap();
        let next = s.next(&from).unwrap();
        assert_eq!(wall_str(&next.with_timezone(&ny)), "2026-03-09 02:30 Mon");
    }

    #[test]
    fn dst_fall_back_slot_repeats() {
        // (i) 01:30 occurs twice on 2026-11-01 in New York: EDT then EST.
        let ny = zone("America/New_York");
        let s = must_parse("30 1 * * *", "America/New_York");
        let from = ny.with_ymd_and_hms(2026, 10, 31, 12, 0, 0).unwrap();
        let got = next_n(&s, from, 3);
        assert_eq!(
            got[0]
                .with_timezone(&ny)
                .format("%Y-%m-%d %H:%M %z")
                .to_string(),
            "2026-11-01 01:30 -0400"
        );
        assert_eq!(
            got[1]
                .with_timezone(&ny)
                .format("%Y-%m-%d %H:%M %z")
                .to_string(),
            "2026-11-01 01:30 -0500"
        );
        assert_ne!(got[0], got[1]);
        assert_eq!(wall_str(&got[2].with_timezone(&ny)), "2026-11-02 01:30 Mon");
    }

    #[test]
    fn names_steps_lists() {
        // (j) Names, `*/15`, lists, and `2/5` (2-max step 5).
        let from = utc(2026, 1, 1, 0, 0);
        let s = must_parse("0 9 * JAN MON", "");
        assert_eq!(wall_str(&s.next(&from).unwrap()), "2026-01-05 09:00 Mon");

        let s = must_parse("*/15 * * * *", "");
        let got = next_n(&s, from, 2);
        assert_eq!(wall_str(&got[0]), "2026-01-01 00:15 Thu");
        assert_eq!(wall_str(&got[1]), "2026-01-01 00:30 Thu");

        let s = must_parse("0 9 1,15 * *", "");
        let got = next_n(&s, from, 2);
        assert_eq!(wall_str(&got[0]), "2026-01-01 09:00 Thu");
        assert_eq!(wall_str(&got[1]), "2026-01-15 09:00 Thu");

        let s = must_parse("0 2/5 * * *", "");
        let hours: Vec<u32> = next_n(&s, from, 4).iter().map(|t| t.hour()).collect();
        assert_eq!(hours, [2, 7, 12, 17]);
    }

    #[test]
    fn invalid_zone_rejected() {
        for tz in ["Foo/Bar", " Foo/Bar "] {
            assert!(parse("0 9 * * *", tz).is_err(), "{tz:?}");
        }
    }

    #[test]
    fn blank_tz_is_unset() {
        // Blank tz: no zone, so the input's zone (UTC here) applies.
        for tz in ["", " ", "  \t "] {
            let next = must_parse("0 9 * * *", tz)
                .next(&utc(2026, 1, 1, 0, 0))
                .unwrap();
            assert_eq!(next, utc(2026, 1, 1, 9, 0));
            assert_eq!(wall_str(&next), "2026-01-01 09:00 Thu");
        }
    }

    #[test]
    fn embedded_tz_prefix_rejected() {
        for expr in ["CRON_TZ=Asia/Kolkata 0 9 * * *", "TZ=UTC 0 9 * * *"] {
            for tz in ["", "America/New_York"] {
                assert!(parse(expr, tz).is_err(), "{expr} / {tz}");
            }
        }
    }

    #[test]
    fn no_tz_follows_input_location() {
        // Go's `time.Local` sentinel follows the input time. Here the input is
        // Kolkata or UTC, so the result follows that input.
        let kol = zone("Asia/Kolkata");
        let s = must_parse("0 9 * * *", "");
        let from_kol = kol.with_ymd_and_hms(2026, 1, 1, 0, 0, 0).unwrap();
        assert_eq!(
            wall_str(&s.next(&from_kol).unwrap()),
            "2026-01-01 09:00 Thu"
        );
        let next = s.next(&utc(2026, 1, 1, 0, 0)).unwrap();
        assert_eq!(next, utc(2026, 1, 1, 9, 0));
    }

    #[test]
    fn local_sentinel_is_unset() {
        let s = must_parse("0 9 * * *", "Local");
        let from = Local.with_ymd_and_hms(2026, 1, 1, 0, 0, 0).unwrap();
        assert_eq!(s.next(&from).unwrap().naive_local().time().hour(), 9);
    }

    #[test]
    fn next_due_max_now_last_slot() {
        // D5: next = next(max(now, last)).
        let now = utc(2026, 12, 11, 12, 0);
        let due = |last: Option<&DateTime<Utc>>| next_due("0 9 * * *", "UTC", last, &now);
        assert_eq!(due(None).unwrap(), utc(2026, 12, 12, 9, 0));
        let past = utc(2026, 12, 11, 9, 0);
        assert_eq!(due(Some(&past)).unwrap(), utc(2026, 12, 12, 9, 0));
        let future = utc(2026, 12, 13, 9, 0);
        assert_eq!(due(Some(&future)).unwrap(), utc(2026, 12, 14, 9, 0));
        assert!(next_due::<Utc>("bogus", "", None, &now).is_err());
        assert!(next_due::<Utc>("@every 1h", "", None, &now).is_err());
    }

    #[test]
    fn no_slot_within_five_years_is_error() {
        // Feb 30 never exists.
        let now = utc(2026, 1, 1, 0, 0);
        assert!(next_due::<Utc>("0 0 30 2 *", "", None, &now).is_err());
    }

    #[test]
    fn fixed_offset_input_keeps_its_zone() {
        let off = FixedOffset::east_opt(5 * 3600 + 1800).unwrap();
        let from = off.with_ymd_and_hms(2026, 1, 1, 0, 0, 0).unwrap();
        let next = must_parse("0 9 * * *", "").next(&from).unwrap();
        assert_eq!(next.offset().local_minus_utc(), 5 * 3600 + 1800);
        assert_eq!(wall_str(&next), "2026-01-01 09:00 Thu");
    }
}
