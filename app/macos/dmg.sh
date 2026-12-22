#!/bin/sh
# Package the already-built release CLI with the project-pinned Node runtime.
set -eu
cd "$(dirname "$0")/../.."
[ "$(uname -s)" = Darwin ] || { echo 'DMGs require macOS' >&2; exit 1; }
target=darwin-$(go env GOHOSTARCH)
out=$PWD/dist/release/$target
image=Hush-$target.dmg
stage=$(mktemp -d /private/tmp/hush-dmg.XXXXXXXX)
umask 022
mount=$stage/mounted
mounted=no
cleanup() {
  if [ "$mounted" = yes ]; then hdiutil detach "$mount" || return 1; fi
  rm -rf "$stage"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# Check the same backend, WASM and attribution inventory as the CLI tarball.
mkdir "$stage/cli"
cp "$out/hush" LICENSE "$stage/cli/"
cp -R app/redistribution/THIRD_PARTY_NOTICES "$stage/cli/"
node app/test/release-notices.mjs "$stage/cli" darwin
sh app/macos/build.sh "$stage/cli/hush" "$stage/image" --release
ln -s /Applications "$stage/image/Applications"
hdiutil create -quiet -volname Hush -fs HFS+ -format UDZO -srcfolder "$stage/image" "$stage/$image"
hdiutil verify -quiet "$stage/$image"
hdiutil attach -readonly -noautoopen -quiet -mountpoint "$mount" "$stage/$image"
mounted=yes
app=$mount/Hush.app
codesign --verify --deep --strict "$app"
if [ -n "${HUSH_RELEASE_VERSION:-}" ]; then
  [ "$(plutil -extract CFBundleShortVersionString raw "$app/Contents/Info.plist")" = "$HUSH_RELEASE_VERSION" ]
  [ "$(plutil -extract CFBundleVersion raw "$app/Contents/Info.plist")" = "$HUSH_RELEASE_VERSION" ]
fi
[ "$(readlink "$mount/Applications")" = /Applications ]
[ "$("$app/Contents/MacOS/node" --version)" = "$(node --version)" ]
node_bin=$(node -p 'process.execPath')
cmp "$app/Contents/Resources/NODE-LICENSE" "$(dirname "$node_bin")/../LICENSE"
cmp "$app/Contents/Resources/LICENSE" LICENSE
diff -r app/redistribution/THIRD_PARTY_NOTICES "$app/Contents/Resources/THIRD_PARTY_NOTICES"
# Verify an actual managed start through the same symlink as the menu action.
# Never inherit a checkout backend, user profile, socket or external Node.
(
  cd "$stage"
  mkdir -p home/.local/bin workspace
  ln -s "$app/Contents/MacOS/hush" home/.local/bin/hush
  cd workspace
  cli() { env -i HOME="$stage/home" PATH="$stage/home/.local/bin:/usr/bin:/bin:/usr/sbin:/sbin" "$stage/home/.local/bin/hush" "$@"; }
  trap 'cli stop --quiet' EXIT
  cli trust grant --cwd .
  # Even if the shell selects a different Node, the app must pin its own.
  printf '#!/bin/sh\nexit 1\n' > "$stage/home/.local/bin/node"
  chmod +x "$stage/home/.local/bin/node"
  cli restart
  cli thread list --json >/dev/null
  cli stop --quiet
  trap - EXIT
)
hdiutil detach -quiet "$mount"
mounted=no
(cd "$stage" && shasum -a 256 "$image" > "$image.sha256")
mv -f "$stage/$image" "$stage/$image.sha256" "$out/"
printf 'Verified %s/%s\n' "$out" "$image"
