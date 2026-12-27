#!/bin/sh
# Build Hush.app: the menu bar app (HushMenu) with the hush CLI beside it.
#   app/macos/build.sh HUSH_BINARY OUT_DIR
# Signs ad hoc. Run `hush service install` from Contents/MacOS/hush so the
# login item is attributed to Hush. Set HUSH_ICON_RENDER=1 to re-render the
# icons from their SVG sources (needs rsvg-convert and iconutil).
set -eu
[ "$(uname -s)" = Darwin ] || { echo "Hush.app is macOS-only" >&2; exit 2; }
case "$#:${3:-}" in
  2:|3:--release) ;;
  *) echo "usage: $0 HUSH_BINARY OUT_DIR [--release]" >&2; exit 2 ;;
esac
here=$(cd "$(dirname "$0")" && pwd)
hush=$1 out=$2 app=$2/Hush.app
[ -x "$hush" ] || { echo "not an executable: $hush" >&2; exit 2; }
if [ "${HUSH_ICON_RENDER:-}" = 1 ]; then
  set=$(mktemp -d)/Hush.iconset
  mkdir -p "$set"
  for s in 16 32 128 256 512; do
    rsvg-convert -w "$s" -h "$s" "$here/icon/Hush.svg" -o "$set/icon_${s}x${s}.png"
    rsvg-convert -w $((s * 2)) -h $((s * 2)) "$here/icon/Hush.svg" -o "$set/icon_${s}x${s}@2x.png"
  done
  iconutil -c icns "$set" -o "$here/icon/Hush.icns"
  rsvg-convert -w 18 -h 18 "$here/icon/MenuTemplate.svg" -o "$here/icon/MenuTemplate.png"
  rsvg-convert -w 36 -h 36 "$here/icon/MenuTemplate.svg" -o "$here/icon/MenuTemplate@2x.png"
fi
mkdir -p "$out"
rm -rf "$app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$here/Info.plist" "$app/Contents/Info.plist"
cp "$here/icon/Hush.icns" "$here/icon/MenuTemplate.png" "$here/icon/MenuTemplate@2x.png" "$app/Contents/Resources/"
swiftc -O -parse-as-library -target "$(uname -m)-apple-macos13.0" \
  -framework AppKit -framework SwiftUI -framework Charts -framework ServiceManagement \
  -o "$app/Contents/MacOS/HushMenu" \
  "$here/HushMenu.swift" "$here/MetricsModels.swift" "$here/MetricsWindow.swift" "$here/HushSetup.swift"
cp "$hush" "$app/Contents/MacOS/hush"
chmod 755 "$app/Contents/MacOS/HushMenu" "$app/Contents/MacOS/hush"
if [ "${3:-}" = --release ]; then
  if [ -n "${HUSH_RELEASE_VERSION:-}" ]; then
    plutil -replace CFBundleShortVersionString -string "$HUSH_RELEASE_VERSION" "$app/Contents/Info.plist"
    plutil -replace CFBundleVersion -string "$HUSH_RELEASE_VERSION" "$app/Contents/Info.plist"
  fi
  root=$here/../..
  resources=$app/Contents/Resources
  node=$(node -p 'process.execPath')
  # Ship only the upstream runtime, not a shim, npm or Homebrew libraries.
  lipo "$node" -verify_arch "$(uname -m)"
  deps=$(otool -L "$node")
  if printf '%s\n' "$deps" | tail -n +2 | grep -Ev '^[[:space:]]+(/usr/lib/|/System/Library/)' >&2; then
    echo "Node.js links non-system libraries; use the pinned mise runtime" >&2
    exit 1
  fi
  cp "$node" "$app/Contents/MacOS/node"
  cp "$(dirname "$node")/../LICENSE" "$resources/NODE-LICENSE"
  cp "$root/LICENSE" "$resources/LICENSE"
  cp -R "$root/app/redistribution/THIRD_PARTY_NOTICES" "$resources/"
  chmod -R a+rX "$app"
  codesign --force --sign - "$app/Contents/MacOS/node"
fi
codesign --force --sign - "$app/Contents/MacOS/hush"
codesign --force --sign - "$app"
codesign --verify --deep --strict "$app"
echo "$app"
