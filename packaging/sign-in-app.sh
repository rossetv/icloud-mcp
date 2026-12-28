#!/bin/bash
# Builds "Find My Sign-In.app", for both architectures in one, signed ad hoc with the hardened
# runtime, and packs it as find-my-sign-in.tar.gz.
#
#   packaging/sign-in-app.sh <output dir>
set -euo pipefail
umask 022 # nobody but its owner writes into the app, wherever it is unpacked

[ $# -eq 1 ] || {
	echo "usage: $0 <output dir>" >&2
	exit 2
}
mkdir -p "$1"
out=$(cd "$1" && pwd)

here=$(cd "$(dirname "$0")" && pwd)
root=$(dirname "$here")
version=${VERSION:-$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo dev)}

# The app is put together out of the way: macOS may take the link of any app it comes across.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
name="Find My Sign-In.app"
app="$work/$name"
mkdir -p "$app/Contents/MacOS"

cp "$here/sign-in/Info.plist" "$app/Contents/Info.plist"
plutil -replace CFBundleVersion -string "$version" "$app/Contents/Info.plist"
plutil -replace CFBundleShortVersionString -string "$version" "$app/Contents/Info.plist"

for arch in arm64 amd64; do
	(
		cd "$root"
		CGO_ENABLED=0 GOOS=darwin GOARCH=$arch \
			go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$work/$arch" ./cmd/find-my-sign-in
	)
done
lipo -create -output "$app/Contents/MacOS/find-my-sign-in" "$work/arm64" "$work/amd64"

codesign --force --sign - --options runtime --identifier io.github.rossetv.icloud-mcp.find-my-sign-in "$app"
codesign --verify --strict "$app"

COPYFILE_DISABLE=1 tar --no-mac-metadata --no-xattrs -czf "$out/find-my-sign-in.tar.gz" -C "$work" "$name"
echo "$out/find-my-sign-in.tar.gz"
