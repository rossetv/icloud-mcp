#!/bin/bash
# Installs a pinned, verified release of iCloud MCP, re-signed with a local code-signing identity.
#
#   sudo deploy/install.sh --version 1.2.3 --sha256 <tarball sha256> --identity "iCloud MCP Local" \
#     --keychain /Library/Keychains/icloud-mcp-signing.keychain-db --user someone
#   sudo deploy/install.sh --make-identity --identity "iCloud MCP Local" \
#     --keychain /Library/Keychains/icloud-mcp-signing.keychain-db
#
# --dry-run prints every command instead of running it, and needs no root.
set -euo pipefail

app_name="iCloud MCP.app"
exe_name="icloud-mcp"
app="/Applications/$app_name"
# Fixed: the app's sandbox entitlements name these two folders.
config_dir="/Library/Application Support/icloud-mcp"
log_dir="/Library/Logs/icloud-mcp"
issuer="https://token.actions.githubusercontent.com"
here="$(cd "$(dirname "$0")" && pwd)"

usage() {
	cat >&2 <<'EOF'
usage: install.sh --version X.Y.Z --sha256 HEX --identity NAME --keychain PATH --user USER
                  [--label LABEL] [--repo OWNER/REPO] [--dry-run]
       install.sh --make-identity --identity NAME --keychain PATH [--dry-run]
EOF
	exit 2
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

version="" sha256="" identity="" keychain="" user="" dry_run=0 make_identity=0
label="io.github.rossetv.icloud-mcp"
repo="rossetv/icloud-mcp"

while [ $# -gt 0 ]; do
	case "$1" in
	--version | --sha256 | --identity | --keychain | --user | --label | --repo)
		[ $# -ge 2 ] || usage
		case "$1" in
		--version) version="$2" ;;
		--sha256) sha256="$2" ;;
		--identity) identity="$2" ;;
		--keychain) keychain="$2" ;;
		--user) user="$2" ;;
		--label) label="$2" ;;
		--repo) repo="$2" ;;
		esac
		shift 2
		;;
	--dry-run) dry_run=1; shift ;;
	--make-identity) make_identity=1; shift ;;
	*) usage ;;
	esac
done

# Prints the command in dry-run mode, runs it otherwise.
run() {
	if [ "$dry_run" = 1 ]; then
		printf '+'
		printf ' %q' "$@"
		printf '\n'
	else
		"$@"
	fi
}

# In dry-run mode everything counts as absent, so the output shows every command.
absent() {
	[ "$dry_run" = 1 ] || { [ ! -e "$1" ] && [ ! -L "$1" ]; }
}

identity_re='^[A-Za-z0-9][A-Za-z0-9 ._-]*$'
[[ "$identity" =~ $identity_re ]] || die "--identity: letters, digits, spaces, dots, dashes and underscores only"
case "$keychain" in
/*.keychain-db) ;;
*) die "--keychain: must be an absolute path ending in .keychain-db" ;;
esac

if [ "$dry_run" = 0 ]; then
	[ "$(id -u)" = 0 ] || die "run with sudo"
	for tool in curl cosign codesign security openssl plutil launchctl; do
		command -v "$tool" >/dev/null || die "$tool not found in PATH"
	done
	work="$(mktemp -d /private/tmp/icloud-mcp-install.XXXXXX)"
else
	work="/private/tmp/icloud-mcp-install.DRYRUN"
fi

keychain_unlocked=0
cleanup() {
	if [ "$dry_run" = 0 ]; then
		if [ "$keychain_unlocked" = 1 ]; then
			security lock-keychain "$keychain" || true
		fi
		rm -rf "$work"
	fi
}
trap cleanup EXIT

if [ "$make_identity" = 1 ]; then
	[ -z "$version$sha256$user" ] || usage
	if [ "$dry_run" = 0 ] && [ -e "$keychain" ]; then
		die "--keychain: $keychain already exists"
	fi
	# A ten-year self-signed certificate: the same identity re-signs every update, so macOS
	# keeps the app's privacy permissions.
	run openssl req -x509 -newkey rsa:3072 -nodes -days 3650 -subj "/CN=$identity" \
		-addext "basicConstraints=critical,CA:false" \
		-addext "keyUsage=critical,digitalSignature" \
		-addext "extendedKeyUsage=critical,codeSigning" \
		-keyout "$work/key.pem" -out "$work/cert.pem"
	# No -p: security asks for the new keychain's password on the terminal.
	run security create-keychain "$keychain"
	keychain_unlocked=1
	run chmod 0600 "$keychain"
	run security set-keychain-settings -l -u -t 300 "$keychain"
	run security import "$work/key.pem" -k "$keychain" -t priv -x -T /usr/bin/codesign
	run security import "$work/cert.pem" -k "$keychain" -t cert
	# Lets codesign use the key without a dialog; asks for the keychain password.
	run security set-key-partition-list -S apple-tool:,apple: -s -t private "$keychain"
	# The admin trust domain, since codesign runs as root during the install.
	run security add-trusted-cert -d -r trustRoot -p codeSign -k "$keychain" "$work/cert.pem"
	run security find-identity -v -p codesigning "$keychain"
	run security lock-keychain "$keychain"
	keychain_unlocked=0
	exit 0
fi

[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "--version: must be X.Y.Z"
[[ "$sha256" =~ ^[0-9a-f]{64}$ ]] || die "--sha256: must be 64 lower-case hex digits"
[[ "$label" =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || die "--label: letters, digits, dots and dashes only"
[[ "$repo" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || die "--repo: must be OWNER/REPO"
[ -n "$user" ] && [ "$user" != root ] || die "--user: the user the service runs as, not root"
uid="$(id -u "$user" 2>/dev/null)" || die "--user: no such user"
[ -f "$keychain" ] || die "--keychain: no such file"

if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then
	arch=arm64
else
	arch=amd64
fi
base="icloud-mcp-$version-darwin-$arch"
tarball="$work/$base.tar.gz"
url="https://github.com/$repo/releases/download/v$version/$base.tar.gz"
# The release workflow runs only by hand from main (never on a tag), so this one exact
# identity proves the release was built by this repository's CI from main.
cert_identity="https://github.com/$repo/.github/workflows/release.yml@refs/heads/main"

# 1. Download, then check the pinned digest and the signature before using a byte of it.
run curl -fsSL --proto =https --retry 3 -o "$tarball" "$url"
run curl -fsSL --proto =https --retry 3 -o "$tarball.sigstore.json" "$url.sigstore.json"
if [ "$dry_run" = 1 ]; then
	echo "+ check sha256 of $tarball is $sha256"
else
	got="$(shasum -a 256 "$tarball" | awk '{print $1}')"
	[ "$got" = "$sha256" ] || die "sha256 of the release does not match the pinned value"
fi
run cosign verify-blob --bundle "$tarball.sigstore.json" \
	--certificate-identity "$cert_identity" \
	--certificate-oidc-issuer "$issuer" "$tarball" ||
	die "the release signature does not check"

# 2. Unpack in the root-only work folder and check the bundle is what the release says.
src="$work/x/$base"
run mkdir "$work/x"
run tar -xzf "$tarball" -C "$work/x"
if [ "$dry_run" = 1 ]; then
	echo "+ check $src holds $app_name, entitlements.plist and Info.plist, and runs $exe_name"
else
	[ -d "$src/$app_name" ] && [ -f "$src/entitlements.plist" ] && [ -f "$src/Info.plist" ] ||
		die "the release is missing the app, its entitlements or its Info.plist"
	cmp -s "$src/Info.plist" "$src/$app_name/Contents/Info.plist" || die "the shipped Info.plist differs from the app's"
	[ "$(plutil -extract CFBundleExecutable raw -o - "$src/Info.plist")" = "$exe_name" ] ||
		die "the app's executable is not $exe_name"
fi

# 3. Re-sign with the local identity; the keychain is unlocked only for this step.
run security unlock-keychain "$keychain"
keychain_unlocked=1
run codesign --force --options runtime --timestamp=none \
	--entitlements "$src/entitlements.plist" -s "$identity" --keychain "$keychain" "$src/$app_name"
run security lock-keychain "$keychain"
keychain_unlocked=0
run codesign --verify --strict "$src/$app_name"
if [ "$dry_run" = 1 ]; then
	echo "+ check codesign -d --entitlements :- of the app equals $src/entitlements.plist"
else
	codesign -d --entitlements :- "$src/$app_name" >"$work/signed.plist" 2>/dev/null
	if ! { plutil -convert xml1 -o "$work/signed.xml" "$work/signed.plist" &&
		plutil -convert xml1 -o "$work/shipped.xml" "$src/entitlements.plist" &&
		cmp -s "$work/signed.xml" "$work/shipped.xml"; }; then
		die "the signed entitlements differ from the shipped ones"
	fi
fi

# 4. Replace the app; root-owned so the user's own processes cannot change it.
plist="/Library/LaunchAgents/$label.plist"
run launchctl bootout "gui/$uid/$label" 2>/dev/null || true
run rm -rf "$app"
run ditto "$src/$app_name" "$app"
run chown -R root:wheel "$app"
run chmod -R go-w "$app"

# 5. Configuration: a root-owned folder; files are created only when absent, never overwritten.
run mkdir -p "$config_dir"
run chown root:wheel "$config_dir"
run chmod 0755 "$config_dir"
if absent "$config_dir/config.json"; then
	run install -m 0644 -o root -g wheel "$here/config.example.json" "$config_dir/config.json"
fi
secret="$config_dir/gateway-secret"
if absent "$secret"; then
	# Readable by the service user alone; openssl writes into the file made with that mode.
	run install -m 0600 -o "$user" -g wheel /dev/null "$secret"
	run openssl rand -out "$secret" -hex 32
fi

# 6. Audit log: the folder is root's, the file the user's but append-only, so it can be added
# to and never rewritten, truncated or removed.
run mkdir -p "$log_dir"
run chown root:wheel "$log_dir"
run chmod 0755 "$log_dir"
if absent "$log_dir/audit.log"; then
	run install -m 0600 -o "$user" -g wheel /dev/null "$log_dir/audit.log"
fi
run chflags sappnd "$log_dir/audit.log"

# 7. LaunchAgent: in /Library/LaunchAgents, root-owned, since the user owns
# ~/Library/LaunchAgents and could swap a file there. Limited to the Aqua session so it runs in
# the user's login session, where the privacy permissions apply. It loads for any user who logs
# in; for another user it cannot read the secrets and exits at start.
run cp "$here/launchagent.plist.example" "$work/agent.plist"
run plutil -replace Label -string "$label" "$work/agent.plist"
run plutil -lint "$work/agent.plist"
run install -m 0644 -o root -g wheel "$work/agent.plist" "$plist"
run launchctl bootstrap "gui/$uid" "$plist"
run launchctl kickstart -k "gui/$uid/$label"
echo "installed $app_name $version for $user"
