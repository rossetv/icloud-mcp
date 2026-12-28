#!/bin/bash
# Builds "iCloud MCP.app" for one architecture, with the photo helper in it, and beside it Find My's
# two programs: the keeper, for the installer, and the sign-in program, for another computer.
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

# The keeper lives outside the app: launchd runs it as a user of its own.
keeper="$out/find-my-keeper"
(
	cd "$root"
	CGO_ENABLED=1 GOOS=darwin GOARCH=$arch CC="clang -arch $clang_arch -mmacosx-version-min=$min_macos" \
		go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$keeper" ./cmd/find-my-keeper
	CGO_ENABLED=0 GOOS=darwin GOARCH=$arch \
		go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$out/find-my-sign-in" ./cmd/find-my-sign-in
)

stamp() { # plist; the version goes in
	plutil -replace CFBundleVersion -string "$version" "$1"
	plutil -replace CFBundleShortVersionString -string "$version" "$1"
}

cp "$here/Info.plist" "$app/Contents/Info.plist"
stamp "$app/Contents/Info.plist"

# The photo helper: an XPC service that only the app around it can start.
helper="$app/Contents/XPCServices/io.github.rossetv.icloud-mcp.photo.xpc"
mkdir -p "$helper/Contents/MacOS"
clang -arch "$clang_arch" -mmacosx-version-min="$min_macos" -fobjc-arc -O2 -I "$root/internal/native/heic" \
	-framework Foundation -framework CoreGraphics -framework ImageIO \
	"$root/helper/photo/main.m" "$root/internal/native/heic/bridge.m" \
	-o "$helper/Contents/MacOS/photo-helper"
cp "$here/photo-helper/Info.plist" "$helper/Contents/Info.plist"
stamp "$helper/Contents/Info.plist"

# sign signs ad hoc and reads back what the signature holds: a signature with no
# sandbox at all passes codesign --verify.
sign() { # path, entitlements file
	codesign --force --sign - --options runtime --entitlements "$2" "$1"
	cmp -s <(codesign -d --entitlements - --xml "$1" 2>/dev/null | plutil -convert xml1 -o - -) \
		<(plutil -convert xml1 -o - "$2") || {
		echo "$0: the signed entitlements of $1 differ from $2" >&2
		exit 1
	}
}
if [ "$sign" = adhoc ]; then
	# The helper first: the app's signature seals it.
	sign "$helper" "$here/photo-helper/photo.entitlements"
	sign "$app" "$here/icloud-mcp.entitlements"
	codesign --force --sign - --options runtime --identifier io.github.rossetv.icloud-mcp.find-my "$keeper"
fi
echo "$app"
