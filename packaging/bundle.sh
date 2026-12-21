#!/bin/bash
# Builds "iCloud MCP.app" for one architecture.
#
#   packaging/bundle.sh <arm64|amd64> <output dir> [--adhoc]
#
# Without --adhoc the bundle is unsigned, for the installer to sign on the Mac
# it runs on. With --adhoc it is signed ad hoc with the entitlements and the
# hardened runtime, for a local run.
set -euo pipefail

usage() {
	echo "usage: $0 <arm64|amd64> <output dir> [--adhoc]" >&2
	exit 2
}

[ $# -ge 2 ] && [ $# -le 3 ] || usage
arch=$1
out=$2
sign=
if [ $# -eq 3 ]; then
	[ "$3" = --adhoc ] || usage
	sign=adhoc
fi
case $arch in
arm64) clang_arch=arm64 ;;
amd64) clang_arch=x86_64 ;;
*) usage ;;
esac

here=$(cd "$(dirname "$0")" && pwd)
root=$(dirname "$here")
version=${VERSION:-$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo dev)}

# Info.plist promises this; in CC, so cgo objects cached for another target are not reused.
min_macos=$(plutil -extract LSMinimumSystemVersion raw -o - "$here/Info.plist")
app="$out/iCloud MCP.app"
rm -rf "$app"
mkdir -p "$app/Contents/MacOS"

(
	cd "$root"
	CGO_ENABLED=1 GOOS=darwin GOARCH=$arch CC="clang -arch $clang_arch -mmacosx-version-min=$min_macos" \
		go build -trimpath -ldflags "-s -w -X main.version=$version" \
		-o "$app/Contents/MacOS/icloud-mcp" ./cmd/icloud-mcp
)

cp "$here/Info.plist" "$app/Contents/Info.plist"
plutil -replace CFBundleVersion -string "$version" "$app/Contents/Info.plist"
plutil -replace CFBundleShortVersionString -string "$version" "$app/Contents/Info.plist"

if [ "$sign" = adhoc ]; then
	codesign --force --sign - --options runtime --entitlements "$here/icloud-mcp.entitlements" "$app"
fi
echo "$app"
