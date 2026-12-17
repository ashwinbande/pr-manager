//! `on_merged: remove` for the daemon (Go `Store.RemoveTrackedPR`).

use super::stack::renumber;
use super::*;

impl Service {
    /// Go `Store.RemoveTrackedPR`, for the daemon's `on_merged: remove`: drops
    /// `url` from `feature` only while that feature is not archived and still
    /// has `on_merged: remove`. `Ok(false)` when a precondition no longer holds.
    pub fn remove_merged_pr(&self, url: &str, feature: &str) -> Result<bool> {
        let repo = PrRef::url(url).repo;
        self.update_tracking(|doc| {
            let Some(fi) = feature_index(doc.value(), feature) else {
                return Ok(false);
            };
            let f = &features_of(doc.value())[fi];
            if is_archived(f) || str_of(f, "on_merged") != "remove" {
                return Ok(false);
            }
            let Some((found, pi)) = find_pr(doc.value(), url) else {
                return Ok(false);
            };
            if found != fi {
                return Ok(false);
            }
            edit(doc.remove_item(&[K("features"), I(fi), K("prs")], pi))?;
            renumber(doc, fi, &repo)?;
            Ok(true)
        })
    }
}
