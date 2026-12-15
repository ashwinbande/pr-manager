#!/bin/bash
# Build pr-manager-gui.app (native SwiftUI front-end for the pr-manager CLI).
# Usage: scripts/build-gui-app.sh [output-dir]   (default: ./pr-manager-gui.app)
# Requires: swiftc, iconutil (Xcode CLT). Ad-hoc signed (local use).
# Memory: no WebView, no Electron. The app spawns the Go `pr-manager`
# binary as a short-lived --json subprocess and exits it.
set -euo pipefail

OUT="${1:-./pr-manager-gui.app}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$OUT/Contents/MacOS" "$OUT/Contents/Resources"
cp "$ROOT/guiapp/Info.plist" "$OUT/Contents/Info.plist"

# Icon: reuse the notify bundle icon when present, else placeholder.
if [ -f "$ROOT/notifyapp/icon1024.png" ]; then
  ICONSET="$TMP/app.iconset"
  mkdir -p "$ICONSET"
  for spec in "16:16" "32:32" "64:32" "128:128" "256:256" "512:512" "1024:512"; do
    sips -z "${spec%%:*}" "${spec%%:*}" "$ROOT/notifyapp/icon1024.png" --out "$ICONSET/icon_${spec//:/_}.png" >/dev/null
  done
  cp "$ICONSET/icon_512_512.png" "$ICONSET/icon_512x512@2x.png"
  cp "$ICONSET/icon_256_256.png" "$ICONSET/icon_256x256@2x.png"
  iconutil -c icns "$ICONSET" -o "$OUT/Contents/Resources/icon.icns"
fi

swiftc -O -o "$OUT/Contents/MacOS/pr-manager-gui" \
  "$ROOT/guiapp/main.swift" \
  "$ROOT/guiapp/Models.swift" \
  "$ROOT/guiapp/Client.swift" \
  "$ROOT/guiapp/ViewModel.swift" \
  "$ROOT/guiapp/MainController.swift" \
  "$ROOT/guiapp/DetailView.swift" \
  "$ROOT/guiapp/Helpers.swift"

codesign --force --deep --sign - "$OUT"
LSREGISTER="/System/Library/Frameworks/CoreServices.framework/Versions/A/Frameworks/LaunchServices.framework/Versions/A/Support/lsregister"
[ -x "$LSREGISTER" ] && "$LSREGISTER" -f "$OUT" || true

echo "built $OUT"
