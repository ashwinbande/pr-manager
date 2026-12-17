// usage: cargo run -p prm-core --example dump -- <config_dir> [pr_url]
// Prints `pr list --json` data, or with a URL `pr show --json` data.
fn main() -> Result<(), Box<dyn std::error::Error>> {
    let mut args = std::env::args_os().skip(1);
    let dir = args
        .next()
        .map_or_else(prm_core::default_config_dir, Into::into);
    let now = chrono::Utc::now();
    let json = match args.next() {
        Some(url) => {
            serde_json::to_string_pretty(&prm_core::show(&dir, &url.to_string_lossy(), now)?)?
        }
        None => serde_json::to_string_pretty(&prm_core::load(&dir, now)?)?,
    };
    println!("{json}");
    Ok(())
}
