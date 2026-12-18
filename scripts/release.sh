#!/bin/sh
# Cut a release: guard checks, then tag vX.Y.Z and push the tag.
# The tag push triggers .github/workflows/release.yml.
#
#   scripts/release.sh v1.2.3            # checks, tests, tag, push
#   scripts/release.sh v1.2.3 --dry-run  # checks only; prints commands
#
# Guards (all must pass): clean tree, on main, HEAD == origin/main,
# valid semver tag not already taken (local or remote), cargo test + (cd legacy-go && go test ./...)
# See docs/releasing.md for bump rules and verification.
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

fail() { echo "error: $*" >&2; exit 1; }

usage() { echo "usage: scripts/release.sh vX.Y.Z [--dry-run]" >&2; exit 2; }

[ $# -ge 1 ] && [ $# -le 2 ] || usage
VERSION=$1
DRY_RUN=0
case "${2:-}" in
    "") ;;
    --dry-run) DRY_RUN=1 ;;
    *) usage ;;
esac

# Semver with optional prerelease suffix: v1.2.3, v1.2.3-rc.1
printf '%s' "$VERSION" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z][0-9A-Za-z.-]*)?$' \
    || fail "not a semver tag: $VERSION (want vX.Y.Z)"

[ -n "$(git status --porcelain)" ] && fail "working tree is dirty; commit or stash first:
$(git status --short)"

BRANCH=$(git branch --show-current)
[ "$BRANCH" = "main" ] || fail "must release from main, not '$BRANCH'"

git fetch --quiet origin main
HEAD=$(git rev-parse HEAD)
REMOTE=$(git rev-parse origin/main)
[ "$HEAD" = "$REMOTE" ] || fail "HEAD ($HEAD) != origin/main ($REMOTE); push or pull first"

[ -z "$(git tag -l "$VERSION")" ] || fail "tag $VERSION already exists locally"
[ -z "$(git ls-remote --tags origin "refs/tags/$VERSION")" ] || fail "tag $VERSION already exists on origin"

if [ "$DRY_RUN" = "1" ]; then
    echo "dry-run: guards passed"
    echo "+ cargo test --manifest-path rust/Cargo.toml"
    echo "+ (cd legacy-go && go test ./...)"
    echo "+ git tag -a $VERSION -m 'pr-manager $VERSION'"
    echo "+ git push origin $VERSION"
    exit 0
fi

cargo test --manifest-path rust/Cargo.toml
(cd legacy-go && go test ./...)
git tag -a "$VERSION" -m "pr-manager $VERSION"
git push origin "$VERSION"
echo "tagged $VERSION and pushed; watch: gh run list --workflow release.yml"
