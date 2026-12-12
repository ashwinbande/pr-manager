#!/bin/bash
# Build pr-manager-notify.app (bundled notification sender with own icon).
# Usage: scripts/build-notify-app.sh [output-dir]   (default: ./pr-manager-notify.app)
# Requires: swiftc, iconutil (Xcode CLT). Ad-hoc signed (local use).
set -euo pipefail

OUT="${1:-./pr-manager-notify.app}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$OUT/Contents/MacOS" "$OUT/Contents/Resources"
cp "$ROOT/notifyapp/Info.plist" "$OUT/Contents/Info.plist"

# Icon: provided 1024 PNG (notifyapp/icon1024.png) or provided .icns
# (notifyapp/icon.icns) wins; else placeholder mark from makeicon.swift.
if [ -f "$ROOT/notifyapp/icon.icns" ]; then
  cp "$ROOT/notifyapp/icon.icns" "$OUT/Contents/Resources/icon.icns"
else
  if [ -f "$ROOT/notifyapp/icon1024.png" ]; then
    cp "$ROOT/notifyapp/icon1024.png" "$TMP/icon1024.png"
  else
    swift "$ROOT/notifyapp/makeicon.swift" "$TMP/icon1024.png"
  fi
fi
if [ ! -f "$OUT/Contents/Resources/icon.icns" ]; then
ICONSET="$TMP/app.iconset"
mkdir -p "$ICONSET"
for spec in "16:16" "32:32" "64:32" "128:128" "256:256" "512:512" "1024:512"; do
  px="${spec%%:*}"
  sips -z "$px" "$px" "$TMP/icon1024.png" --out "$ICONSET/icon_${spec//:/_}.png" >/dev/null
done
cp "$ICONSET/icon_512_512.png" "$ICONSET/icon_512x512@2x.png"
cp "$ICONSET/icon_256_256.png" "$ICONSET/icon_256x256@2x.png"
cp "$ICONSET/icon_128_128.png" "$ICONSET/icon_128x128@2x.png"
cp "$ICONSET/icon_64_32.png" "$ICONSET/icon_32x32@2x.png"
cp "$ICONSET/icon_32_32.png" "$ICONSET/icon_16x16@2x.png"
iconutil -c icns "$ICONSET" -o "$OUT/Contents/Resources/icon.icns"
fi

# Helper binary
swiftc -O -o "$OUT/Contents/MacOS/pr-manager-notify" "$ROOT/notifyapp/main.swift" \
  -framework UserNotifications

# Ad-hoc sign, then register with LaunchServices so macOS knows the bundle.
codesign --force --deep --sign - "$OUT"
LSREGISTER="/System/Library/Frameworks/CoreServices.framework/Versions/A/Frameworks/LaunchServices.framework/Versions/A/Support/lsregister"
[ -x "$LSREGISTER" ] && "$LSREGISTER" -f "$OUT" || true

echo "built $OUT"
