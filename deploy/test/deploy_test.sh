#!/bin/bash
# Runs deploy/install.sh and deploy/uninstall.sh for real against a temporary folder that stands
# in for the Mac, without root, network or a keychain: id says root, stat shows this user's files
# as root's, and the tools that need root, the network or a keychain are stubs that record their
# calls. Run: deploy/test/deploy_test.sh
set -uo pipefail

deploy="$(cd -P "$(dirname "$0")/.." && pwd -P)"
repo="$(dirname "$deploy")"
tmp="$(cd "$(mktemp -d)" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT
export TEST_REPO="$repo" TEST_TMP="$tmp"
failures=0
label=io.github.rossetv.icloud-mcp

fail() {
	echo "FAIL: $*" >&2
	failures=$((failures + 1))
}

# --- stubs: each test's folder is $T; stubs read their settings from $T/ctl and log to $T/calls.
stubs="$tmp/bin"
mkdir "$stubs"
stub() { # name; the body comes on stdin
	{
		echo '#!/bin/bash'
		echo "echo \"$1 \$*\" >>\"\$T/calls\""
		cat
	} >"$stubs/$1"
	chmod +x "$stubs/$1"
}
stub id <<'EOF'
case "$*" in
-u) cat "$T/ctl/uid" ;;
"-u root") echo 0 ;;
"-u no-such-user") exit 1 ;;
-u\ *) echo 4242 ;;
*) exit 1 ;;
esac
EOF
# The folders above the checkout and the temporary folder show as root's, mode 0755, wherever the
# suite runs (a sticky world-writable folder such as /tmp would be refused for real), unless
# ctl/real-owner names them.
stub stat <<'EOF'
[ "${*: -1}" != "$(cat "$T/ctl/real-owner" 2>/dev/null)" ] || exec /usr/bin/stat "$@"
if [ "$1 $2" = "-f %u %Lp" ] && [ $# = 3 ]; then
	[ "$3" != / ] || { echo "0 755"; exit 0; }
	for r in "$TEST_REPO/" "$TEST_TMP/"; do
		case "$r" in "$3"/*) echo "0 755"; exit 0 ;; esac
	done
fi
/usr/bin/stat "$@" | awk -v me="$(/usr/bin/id -u)" '$1 == me { $1 = 0 } 1'
exit "${PIPESTATUS[0]}"
EOF
stub dscl <<'EOF'
echo "<plist version=\"1.0\"><dict><key>dsAttrTypeStandard:NFSHomeDirectory</key><array><string>$T/home</string></array></dict></plist>"
EOF
stub sysctl <<'EOF'
echo 1
EOF
stub curl <<'EOF'
while [ $# -gt 0 ]; do
	[ "$1" = -o ] && { out="$2"; shift; }
	url="$1"
	shift
done
# $T/ctl/link-app: a link takes the app's place while it downloads.
if [ -e "$T/ctl/link-app" ] && [ ! -L "$T/mac/Applications/iCloud MCP.app" ]; then
	rm -rf "$T/mac/Applications/iCloud MCP.app"
	ln -s "$T/target" "$T/mac/Applications/iCloud MCP.app"
fi
case "$url" in
*.sigstore.json) echo '{}' >"$out" ;;
*) cp "$(cat "$T/ctl/release")" "$out" ;;
esac
EOF
stub cosign <<'EOF'
case "$1" in
version) echo "GitVersion:    $(cat "$T/ctl/cosign-version")" ;;
verify-blob) exit "$(cat "$T/ctl/cosign-status")" ;;
esac
EOF
stub codesign <<'EOF'
case " $* " in
*" -d "*)
	case "${*: -1}" in
	*.xpc) cat "$T/ctl/signed-helper.plist" ;;
	*) cat "$T/ctl/signed.plist" ;;
	esac
	;;
esac
EOF
# security -i reads its commands from stdin: only the command's name is logged, never the password.
# The unlock exits 0 when the password sent matches $T/ctl/password, 51 when not.
stub security <<'EOF'
case "$1" in
-i)
	read -r cmd rest
	echo "security-i $cmd" >>"$T/calls"
	pw="${rest#-p }"
	pw="${pw%% *}"
	if [ "$pw" != "$(cat "$T/ctl/password" 2>/dev/null)" ]; then
		echo "security: SecKeychainUnlock: The user name or passphrase you entered is not correct." >&2
		echo "unlock-keychain: returned -25293" >&2
		exit 51
	fi
	: >"$T/unlocked"
	;;
lock-keychain) rm -f "$T/unlocked" ;;
create-keychain) : >"$2" ;;
delete-keychain) rm -f "$2" ;;
import) [ ! -e "$T/ctl/fail-import" ] ;;
find-certificate) echo CERT ;;
esac
EOF
stub openssl <<'EOF'
if [ "$1" = rand ]; then
	echo fresh >"$3"
	exit
fi
while [ $# -gt 0 ]; do
	case "$1" in -keyout | -out) : >"$2" ;; esac
	shift
done
EOF
stub install <<'EOF'
args=()
while [ $# -gt 0 ]; do
	case "$1" in
	-o | -g) shift 2 ;;
	*) args+=("$1"); shift ;;
	esac
done
exec /usr/bin/install "${args[@]}"
EOF
stub ditto <<'EOF'
exec /usr/bin/ditto "$@"
EOF
stub sudo <<'EOF'
[ "$1" = -u ] && shift 2
exec "$@"
EOF
stub sleep </dev/null
# rm-fails: the app cannot be removed.
stub rm <<'EOF2'
if [ -e "$T/ctl/rm-fails" ]; then
	for a; do
		case "$a" in *"iCloud MCP.app") echo "rm: failed" >&2; exit 1 ;; esac
	done
fi
exec /bin/rm "$@"
EOF2
stub mv <<'EOF2'
[ ! -e "$T/ctl/mv-fails" ] || { echo "mv: failed" >&2; exit 1; }
# restore-fails: the old app cannot be moved back out of its root-only folder.
if [ -e "$T/ctl/restore-fails" ]; then
	case "${*: -2:1}" in */previous/*) echo "mv: failed" >&2; exit 1 ;; esac
fi
exec /bin/mv "$@"
EOF2
# macOS refuses to change the owner or mode of an append-only file, root too: chflags keeps the
# flag per path in $T/flags, and chown and chmod fail on a path that holds it.
stub chflags <<'EOF2'
last="${*: -1}"
case "$*" in
*nosappnd*) rm -f "$T/flags/${last//\//_}" ;;
*sappnd*) : >"$T/flags/${last//\//_}" ;;
esac
EOF2
stub chown <<'EOF2'
last="${*: -1}"
[ ! -e "$T/flags/${last//\//_}" ] || { echo "chown: Operation not permitted" >&2; exit 1; }
EOF2
stub chmod <<'EOF2'
last="${*: -1}"
[ ! -e "$T/flags/${last//\//_}" ] || { echo "chmod: Operation not permitted" >&2; exit 1; }
exec /bin/chmod "$@"
EOF2
# Before it is bootstrapped into the user's session, print finds the service for as many polls as
# $T/ctl/lingers holds; "forever" never lets go. Once bootstrapped it shows a pid, unless
# $T/ctl/agent-down says the new agent dies at once, and $T/ctl/old-down that the old one does
# too once the rollback starts it (the second bootstrap).
stub launchctl <<'EOF'
case "$*" in
"bootstrap system "*)
	# $T/ctl/rotate-fails: the first start of the rotation job fails; the rollback's own works.
	[ ! -e "$T/ctl/rotate-fails" ] || [ "$(grep -c '^launchctl bootstrap system ' "$T/calls")" -gt 1 ] || exit 1
	# $T/ctl/rotate-restore-fails: the rollback cannot start the old rotation job again.
	[ ! -e "$T/ctl/rotate-restore-fails" ] || [ "$(grep -c '^launchctl bootstrap system ' "$T/calls")" -le 1 ] || exit 1
	;;
"kickstart "*)
	# $T/ctl/kickstart-status: the first start fails with this exit code.
	[ ! -e "$T/ctl/kickstart-status" ] || [ "$(grep -c '^launchctl kickstart ' "$T/calls")" -gt 1 ] || exit "$(cat "$T/ctl/kickstart-status")"
	;;
"bootstrap gui/"*) : >"$T/booted" ;;
"bootout gui/"*) rm -f "$T/booted" ;;
esac
if [ "$1" = print ] && [ -e "$T/booted" ]; then
	rolled="$(grep -c '^launchctl bootstrap gui/' "$T/calls")"
	if [ -e "$T/ctl/agent-down" ] && { [ "$rolled" -lt 2 ] || [ -e "$T/ctl/old-down" ]; }; then echo "state = waiting"; else echo "pid = $(cat "$T/ctl/pid-after" 2>/dev/null || echo 99)"; fi
	exit 0
fi
if [ "$1" = print ]; then
	# $T/ctl/old-pid: the pid the old service shows while it is still loaded.
	[ ! -e "$T/ctl/old-pid" ] || echo "pid = $(cat "$T/ctl/old-pid")"
	n="$(cat "$T/ctl/lingers" 2>/dev/null || echo 0)"
	[ "$n" = forever ] && exit 0
	[ "$n" -gt 0 ] || exit 1
	echo $((n - 1)) >"$T/ctl/lingers"
fi
EOF

# --- releases: the shipped one, ones that ask for an extra entitlement, and one without the helper.
ents="$repo/packaging/icloud-mcp.entitlements"
helper_ents="$repo/packaging/photo-helper/photo.entitlements"
helper_path="Contents/XPCServices/io.github.rossetv.icloud-mcp.photo.xpc"
broaden() { # entitlements, output
	sed 's|<dict>|<dict><key>com.apple.security.files.downloads.read-write</key><true/>|' "$1" >"$2"
}
broad="$tmp/broad.entitlements"
broaden "$ents" "$broad"
broad_helper="$tmp/broad-helper.entitlements"
broaden "$helper_ents" "$broad_helper"
make_release() { # name, entitlements, the helper's (none: no helper)
	local d="$tmp/fx/$1/icloud-mcp-1.2.3-darwin-arm64"
	mkdir -p "$d/iCloud MCP.app/Contents/MacOS"
	cp "$repo/packaging/Info.plist" "$d/iCloud MCP.app/Contents/Info.plist"
	cp "$repo/packaging/Info.plist" "$d/Info.plist"
	printf '#!/bin/sh\n' >"$d/iCloud MCP.app/Contents/MacOS/icloud-mcp"
	chmod +x "$d/iCloud MCP.app/Contents/MacOS/icloud-mcp"
	cp "$2" "$d/entitlements.plist"
	if [ -n "${3:-}" ]; then
		mkdir -p "$d/iCloud MCP.app/$helper_path/Contents/MacOS"
		printf '#!/bin/sh\n' >"$d/iCloud MCP.app/$helper_path/Contents/MacOS/photo-helper"
		chmod +x "$d/iCloud MCP.app/$helper_path/Contents/MacOS/photo-helper"
		cp "$3" "$d/photo-helper.entitlements.plist"
	fi
	tar -czf "$tmp/fx/$1.tar.gz" -C "$tmp/fx/$1" "icloud-mcp-1.2.3-darwin-arm64"
	shasum -a 256 "$tmp/fx/$1.tar.gz" | awk '{print $1}'
}
sha="$(make_release good "$ents" "$helper_ents")"
broad_sha="$(make_release broad "$broad" "$helper_ents")"
broad_helper_sha="$(make_release broad-helper "$ents" "$broad_helper")"
alone_sha="$(make_release no-helper "$ents")"

# --- each test gets a fresh Mac in its own folder.
n=0
fresh() {
	n=$((n + 1))
	T="$tmp/t$n"
	mac="$T/mac"
	app="$mac/Applications/iCloud MCP.app"
	config_dir="$mac/Library/Application Support/icloud-mcp"
	log_dir="$mac/Library/Logs/icloud-mcp"
	agent="$T/home/Library/LaunchAgents/$label.plist"
	daemon="$mac/Library/LaunchDaemons/$label.rotate.plist"
	keychain="$mac/Library/Keychains/signing.keychain-db"
	mkdir -p "$T/ctl" "$T/flags" "$T/home/Library" "$mac/Applications" "$mac/Library/LaunchAgents" "$mac/Library/LaunchDaemons" "$mac/Library/Keychains" "$mac/Library/Logs"
	: >"$T/calls"
	echo 0 >"$T/ctl/uid"
	echo "$tmp/fx/good.tar.gz" >"$T/ctl/release"
	echo v3.1.5 >"$T/ctl/cosign-version"
	echo 0 >"$T/ctl/cosign-status"
	cp "$ents" "$T/ctl/signed.plist"
	cp "$helper_ents" "$T/ctl/signed-helper.plist"
	: >"$keychain"
	chmod 0600 "$keychain"
	install_args=(--version 1.2.3 --sha256 "$sha" --identity "Local Signer" --keychain "$keychain" --user testowner)
}

run() { # script, then its arguments; output in $out, status in $status
	local script="$1"
	shift
	out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" "$deploy/$script" "$@" 2>&1)"
	status=$?
}

called() { grep -qE -- "$1" "$T/calls"; }

expect_refused() { # test name
	[ "$status" != 0 ] || fail "$1: accepted"
}

# Nothing on the Mac changed: no app, configuration, logs or agent, and no tool that changes state ran.
expect_untouched() { # test name
	local p
	for p in "$app" "$app.new" "$config_dir" "$log_dir" "$agent"; do
		[ ! -e "$p" ] || fail "$1: $p was made"
	done
	if grep -E '^(codesign|security|launchctl|chown|chflags|install|sudo|openssl) ' "$T/calls" >/dev/null; then
		fail "$1: changed the Mac: $(grep -E '^(codesign|security|launchctl|chown|chflags|install|sudo|openssl) ' "$T/calls" | head -1)"
	fi
}

# --- a full install puts every piece in place.
fresh
echo old >"$mac/Library/LaunchAgents/$label.plist"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "install: exit $status: $out"
[ -x "$app/Contents/MacOS/icloud-mcp" ] || fail "install: app not in place"
[ ! -e "$app.new" ] || fail "install: staged app left behind"
cmp -s "$deploy/config.example.json" "$config_dir/config.json" || fail "install: config not written"
[ "$(cat "$config_dir/gateway-secret" 2>/dev/null)" = fresh ] || fail "install: secret not made"
[ -f "$log_dir/audit.log" ] && [ -f "$log_dir/stderr.log" ] || fail "install: logs not made"
[ "$(plutil -extract Label raw -o - "$agent" 2>/dev/null)" = "$label" ] || fail "install: agent not in the user's LaunchAgents"
[ "$(stat -f %Lp "$agent" 2>/dev/null)" = 644 ] || fail "install: agent not mode 0644"
[ ! -e "$mac/Library/LaunchAgents/$label.plist" ] || fail "install: agent for every user left in /Library/LaunchAgents"
called "^sudo -u #4242 " || fail "install: agent not written as the user"
called "^launchctl bootstrap gui/4242 $agent\$" || fail "install: agent not bootstrapped in the user's session"
called '^cosign verify-blob .*--certificate-identity https://github\.com/rossetv/icloud-mcp/\.github/workflows/release\.yml@refs/heads/main --certificate-oidc-issuer https://token\.actions\.githubusercontent\.com ' ||
	fail "install: signature not checked against the main-branch workflow"
called "^codesign --force .*--entitlements $ents -s Local Signer " || fail "install: not signed with the checkout's entitlements"
helper_at="$(grep -nE "^codesign --force .*--entitlements $helper_ents -s Local Signer .*/$helper_path\$" "$T/calls" | cut -d: -f1)"
app_at="$(grep -nE "^codesign --force .*--entitlements $ents -s Local Signer " "$T/calls" | cut -d: -f1)"
[ -n "$helper_at" ] && [ "$helper_at" -lt "$app_at" ] || fail "install: photo helper not signed with its own entitlements before the app"
[ -x "$app/$helper_path/Contents/MacOS/photo-helper" ] || fail "install: photo helper not in place"
called '^chown -R root:wheel .*/stage/iCloud MCP\.app$' || fail "install: app not root-owned before it is moved into place"
called '^ditto .*/stage/iCloud MCP\.app$' || fail "install: app not staged in the work folder"
grep -E '^(ditto|chown|chmod) ' "$T/calls" | grep -qF "$mac/Applications" && fail "install: copied or changed something under /Applications before the move"
called "^mv -h .*/stage/iCloud MCP\\.app $app\$" || fail "install: the staged app is not moved with mv -h"
called "^install -m 0600 -o 4242 -g wheel /dev/null .*/gateway-secret\$" || fail "install: secret not the user's alone"
called "^chflags -h sappnd $log_dir/audit\.log\$" || fail "install: audit log not append-only"
called "^install -m 0600 -o 4242 -g wheel /dev/null $log_dir/stderr\.log\$" || fail "install: error log not the user's alone"
[ "$(plutil -extract Label raw -o - "$daemon" 2>/dev/null)" = "$label.rotate" ] || fail "install: rotation job not in LaunchDaemons"
[ "$(plutil -extract ProgramArguments.2 raw -o - "$daemon" 2>/dev/null)" = --rotate-audit ] &&
	[ "$(plutil -extract ProgramArguments.4 raw -o - "$daemon" 2>/dev/null)" = testowner ] &&
	[ "$(plutil -extract ProgramArguments.6 raw -o - "$daemon" 2>/dev/null)" = "$label" ] || fail "install: rotation job does not rotate for the user and label"
[ "$(plutil -extract ProgramArguments raw -o - "$daemon" 2>/dev/null)" = 7 ] || fail "install: rotation job has an argument too many"
[ "$(plutil -extract ProgramArguments.1 raw -o - "$daemon" 2>/dev/null)" = "/Library/Application Support/icloud-mcp/install.sh" ] ||
	fail "install: rotation job does not run the root-owned copy"
cmp -s "$deploy/install.sh" "$config_dir/install.sh" || fail "install: root-owned copy of the script not made"
[ "$(stat -f %Lp "$daemon" 2>/dev/null)" = 644 ] || fail "install: rotation job not mode 0644"
called "^launchctl bootstrap system $daemon\$" || fail "install: rotation job not bootstrapped in the system domain"
flag_at="$(grep -nE "^chflags -h sappnd $log_dir/audit\\.log\$" "$T/calls" | head -1 | cut -d: -f1)"
start_at="$(grep -nE '^launchctl (bootstrap gui|kickstart)' "$T/calls" | head -1 | cut -d: -f1)"
[ -n "$flag_at" ] && [ -n "$start_at" ] && [ "$flag_at" -lt "$start_at" ] || fail "install: agent started before the audit log was made append-only"
lock="$(grep -nE '^security lock-keychain' "$T/calls" | head -1 | cut -d: -f1)"
chown_at="$(grep -nE '^chown ' "$T/calls" | head -1 | cut -d: -f1)"
[ -n "$lock" ] && [ -n "$chown_at" ] && [ "$lock" -lt "$chown_at" ] || fail "install: keychain still unlocked when the app is replaced"

# --- an update replaces the app and keeps the configuration and the secret.
echo mine >"$config_dir/config.json"
echo old-secret >"$config_dir/gateway-secret"
touch "$app/stale"
: >"$T/calls"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "update: exit $status: $out"
[ "$(cat "$config_dir/config.json")" = mine ] || fail "update: config overwritten"
[ "$(cat "$config_dir/gateway-secret")" = old-secret ] || fail "update: secret overwritten"
called '^openssl rand' && fail "update: made a new secret"
[ ! -e "$app/stale" ] || fail "update: old app not replaced"
called "^launchctl bootout system/$label\\.rotate\$" || fail "update: old rotation job not stopped before it is replaced"

old_agent_plist() { # the user's installed agent plist, which a rollback may start again
	mkdir -p "$(dirname "$agent")"
	plutil -create xml1 "$agent"
	plutil -insert Label -string "$label" "$agent"
}

# --- an old service that takes a few polls to end does not stop the install.
fresh
echo 3 >"$T/ctl/lingers"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "lingering service: exit $status: $out"
boot_at="$(grep -nE '^launchctl bootstrap ' "$T/calls" | head -1 | cut -d: -f1)"
[ "$(head -n "$boot_at" "$T/calls" | grep -c '^launchctl print ')" = 4 ] || fail "lingering service: not polled until gone"
last_print="$(head -n "$boot_at" "$T/calls" | grep -nE '^launchctl print ' | tail -1 | cut -d: -f1)"
[ "$last_print" -lt "$boot_at" ] || fail "lingering service: bootstrapped before it ended"

# --- one that never ends stops the install with the old app still in place.
fresh
mkdir -p "$app/Contents"
echo old >"$app/Contents/marker"
echo forever >"$T/ctl/lingers"
old_agent_plist
run install.sh "${install_args[@]}"
[ "$status" = 5 ] || fail "service that never ends: exit $status, not 5: $out"
[ "$(cat "$app/Contents/marker" 2>/dev/null)" = old ] || fail "service that never ends: the old app was replaced"
called '^launchctl bootstrap gui/' || fail "service that never ends: the old agent was not started again"
case "$out" in *"did not stop"*) ;; *) fail "service that never ends: no plain message: $out" ;; esac
case "$out" in *"nothing changed"*) ;; *) fail "service that never ends: not said nothing changed: $out" ;; esac
[ ! -e "$config_dir/previous" ] || fail "service that never ends: the app was set aside"

# --- the old process that lingers after the bootout is not a restart: only a different pid counts.
fresh
mkdir -p "$app/Contents"
echo forever >"$T/ctl/lingers"
echo 7 >"$T/ctl/old-pid"
echo 7 >"$T/ctl/pid-after"
old_agent_plist
run install.sh "${install_args[@]}"
[ "$status" = 4 ] || fail "same pid after the restart: exit $status, not 4: $out"
fresh
mkdir -p "$app/Contents"
echo forever >"$T/ctl/lingers"
echo 7 >"$T/ctl/old-pid"
echo 8 >"$T/ctl/pid-after"
old_agent_plist
run install.sh "${install_args[@]}"
[ "$status" = 5 ] || fail "fresh pid after the restart: exit $status, not 5: $out"

# --- a plist path the owner made a FIFO is never given to launchctl when the old service will not stop.
fresh
mkdir -p "$app/Contents" "$(dirname "$agent")"
mkfifo "$agent"
echo forever >"$T/ctl/lingers"
run_bounded_early() { out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" perl -e 'alarm 20; exec @ARGV' "$deploy/install.sh" "$@" 2>&1)"; status=$?; }
run_bounded_early "${install_args[@]}"
[ "$status" = 4 ] || fail "slow stop, FIFO plist: exit $status, not 4: $out"
called "^launchctl bootstrap gui/4242 $agent\$" && fail "slow stop, FIFO plist: the FIFO was given to launchctl"

# --- a wrong digest stops before anything changes.
fresh
run install.sh "${install_args[@]/$sha/$broad_sha}"
expect_refused "wrong sha256"
[ "$status" = 1 ] || fail "wrong sha256: exit $status, not 1"
expect_untouched "wrong sha256"

# --- a signature that does not check stops before anything changes.
fresh
echo 1 >"$T/ctl/cosign-status"
run install.sh "${install_args[@]}"
expect_refused "bad signature"
expect_untouched "bad signature"

# --- a cosign too old for the release's bundle is refused before the download.
fresh
echo v2.4.1 >"$T/ctl/cosign-version"
run install.sh "${install_args[@]}"
expect_refused "cosign 2"
called '^curl ' && fail "cosign 2: downloaded"

# --- a release that asks for more entitlements than the checkout's is refused.
fresh
echo "$tmp/fx/broad.tar.gz" >"$T/ctl/release"
run install.sh "${install_args[@]/$sha/$broad_sha}"
expect_refused "broadened release"
expect_untouched "broadened release"

# --- a signature that carries more entitlements than the checkout's is refused.
fresh
cp "$broad" "$T/ctl/signed.plist"
run install.sh "${install_args[@]}"
expect_refused "broadened signature"
[ ! -e "$app" ] && [ ! -e "$app.new" ] || fail "broadened signature: app installed"

# --- the photo helper: a release without it, or with other entitlements for it, is refused.
fresh
echo "$tmp/fx/no-helper.tar.gz" >"$T/ctl/release"
run install.sh "${install_args[@]/$sha/$alone_sha}"
expect_refused "release without the helper"
case "$out" in *"missing the photo helper"*) ;; *) fail "release without the helper: no plain message: $out" ;; esac
expect_untouched "release without the helper"
fresh
echo "$tmp/fx/broad-helper.tar.gz" >"$T/ctl/release"
run install.sh "${install_args[@]/$sha/$broad_helper_sha}"
expect_refused "broadened helper in the release"
expect_untouched "broadened helper in the release"

# --- a helper signed with more than the checkout's, or with nothing at all, is refused.
for signed in "$broad_helper" /dev/null; do
	fresh
	cp "$signed" "$T/ctl/signed-helper.plist"
	run install.sh "${install_args[@]}"
	expect_refused "helper signed as $signed"
	[ ! -e "$app" ] || fail "helper signed as $signed: app installed"
done

# --- a symbolic link at any path the install writes is refused, and its target left alone.
for rel in "Applications/iCloud MCP.app" \
	"Library/Application Support/icloud-mcp/gateway-secret" \
	"Library/Application Support/icloud-mcp/config.json" "Library/Logs/icloud-mcp/audit.log"; do
	fresh
	mkdir -p "$(dirname "$mac/$rel")" "$T/target"
	echo keep >"$T/target/file"
	ln -s "$T/target/file" "$mac/$rel"
	run install.sh "${install_args[@]}"
	expect_refused "link at $rel"
	[ "$(cat "$T/target/file")" = keep ] || fail "link at $rel: target changed"
	[ ! -e "$app/Contents" ] || fail "link at $rel: app installed"
	called '^(codesign|launchctl|chown|install) ' && fail "link at $rel: changed the Mac"
done

# --- the checkout root runs from must be root's, up to /.
checkout_refused() { # name, path whose real owner shows
	fresh
	echo "$2" >"$T/ctl/real-owner"
	run "$3" "${@:4}"
	expect_refused "$1"
	[ "$status" = 1 ] || fail "$1: exit $status, not 1"
	case "$out" in *"must be root's"*) ;; *) fail "$1: no plain message: $out" ;; esac
	called '^(codesign|launchctl|chown|install|curl|security) ' && fail "$1: ran a tool before refusing"
}
fresh
checkout_refused "script not root's" "$deploy/install.sh" install.sh "${install_args[@]}"
checkout_refused "deploy folder not root's" "$deploy" install.sh "${install_args[@]}"
checkout_refused "checkout folder not root's" "$repo" install.sh "${install_args[@]}"
checkout_refused "config example not root's" "$deploy/config.example.json" install.sh "${install_args[@]}"
checkout_refused "entitlements not root's" "$repo/packaging/icloud-mcp.entitlements" install.sh "${install_args[@]}"
checkout_refused "packaging folder not root's" "$repo/packaging" install.sh "${install_args[@]}"
checkout_refused "helper entitlements not root's" "$repo/packaging/photo-helper/photo.entitlements" install.sh "${install_args[@]}"
checkout_refused "helper's folder not root's" "$repo/packaging/photo-helper" install.sh "${install_args[@]}"
checkout_refused "make-identity from a checkout not root's" "$repo" install.sh --make-identity --identity "Local Signer" --keychain "$tmp/none.keychain-db"
checkout_refused "uninstall from a checkout not root's" "$repo" uninstall.sh --user testowner
expect_untouched "checkout not root's"

# --- the signing keychain must be root's alone.
fresh
chmod 0644 "$keychain"
run install.sh "${install_args[@]}"
expect_refused "keychain readable by others"
fresh
chmod 0775 "$mac/Library/Keychains"
run install.sh "${install_args[@]}"
expect_refused "keychain in a group-writable folder"
chmod 0755 "$mac/Library/Keychains"
fresh
mv "$keychain" "$T/real.keychain-db"
ln -s "$T/real.keychain-db" "$keychain"
run install.sh "${install_args[@]}"
expect_refused "keychain is a link"
fresh
echo "$mac/Library" >"$T/ctl/real-owner"
run install.sh "${install_args[@]}"
expect_refused "keychain under a folder that is not root's"

# --- the keychain password comes from a root-only file; it is never on a command line.
password='Sup3r+Secret/pw=='
pw_file() { # makes the password file and adds the flag to the install arguments
	mkdir -p "$T/secrets"
	chmod 0700 "$T/secrets"
	printf '%s\n' "$password" >"$T/secrets/pw"
	chmod 0600 "$T/secrets/pw"
	echo "$password" >"$T/ctl/password"
	install_args+=(--keychain-password-file "$T/secrets/pw")
}
old_app() { # an installed app the rollback tests can look for
	mkdir -p "$app/Contents"
	echo old >"$app/Contents/marker"
}

fresh
pw_file
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "password file: exit $status: $out"
called '^security-i unlock-keychain$' || fail "password file: keychain not unlocked through security -i"
called '^security unlock-keychain' && fail "password file: asked for the password on the terminal"
grep -qF -- "$password" "$T/calls" && fail "password file: the password is in a logged command"
grep -qF -- "Secret" "$T/calls" && fail "password file: part of the password is in a logged command"
unlock_at="$(grep -nE '^security-i ' "$T/calls" | head -1 | cut -d: -f1)"
lock="$(grep -nE '^security lock-keychain' "$T/calls" | head -1 | cut -d: -f1)"
[ -n "$unlock_at" ] && [ -n "$lock" ] && [ "$unlock_at" -lt "$lock" ] || fail "password file: keychain not locked again"

refuse_pw() { # test name, a command that spoils the file
	fresh
	pw_file
	old_app
	"$2"
	run install.sh "${install_args[@]}"
	expect_refused "$1"
	[ "$status" = 1 ] || fail "$1: exit $status, not 1"
	[ "$(cat "$app/Contents/marker")" = old ] || fail "$1: the old app was touched"
	called '^(security|launchctl|codesign)' && fail "$1: ran a tool before refusing"
}
spoil_link() { mv "$T/secrets/pw" "$T/real-pw" && ln -s "$T/real-pw" "$T/secrets/pw"; }
spoil_owner() { echo "$T/secrets/pw" >"$T/ctl/real-owner"; }
spoil_mode() { chmod 0644 "$T/secrets/pw"; }
spoil_chars() { printf 'pw word; lock-keychain\n' >"$T/secrets/pw"; }
spoil_empty() { : >"$T/secrets/pw"; }
spoil_dir() { chmod 0770 "$T/secrets"; }
refuse_pw "password file that is a link" spoil_link
refuse_pw "password file not owned by root" spoil_owner
refuse_pw "password file readable by others" spoil_mode
refuse_pw "password with characters security -i would split" spoil_chars
refuse_pw "empty password file" spoil_empty
refuse_pw "password file in a group-writable folder" spoil_dir
spoil_ancestor() { echo "$T" >"$T/ctl/real-owner"; }
refuse_pw "password file under a folder that is not root's" spoil_ancestor

# A password that does not unlock the keychain stops the install before the app is touched.
fresh
pw_file
old_app
echo different >"$T/ctl/password"
run install.sh "${install_args[@]}"
[ "$status" = 1 ] || fail "wrong password: exit $status, not 1"
case "$out" in *"does not unlock"*) ;; *) fail "wrong password: no plain message: $out" ;; esac
[ "$(cat "$app/Contents/marker")" = old ] || fail "wrong password: the old app was touched"
called '^launchctl bootout' && fail "wrong password: stopped the service"

# --- a new agent that is not running is replaced by the old app, started again.
fresh
old_app
touch "$T/ctl/agent-down"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "agent down: exit $status, not 3: $out"
[ "$(cat "$app/Contents/marker" 2>/dev/null)" = old ] || fail "agent down: the old app was not put back"
[ ! -e "$config_dir/previous" ] || fail "agent down: aside copy left behind"
[ "$(grep -c '^launchctl bootstrap gui/' "$T/calls")" = 2 ] || fail "agent down: the old agent was not started again"
called '^launchctl kickstart -k gui/4242/' || fail "agent down: no restart"

# --- a failed health check leaves no new root-run copy of the script and no rotation job behind.
fresh
old_app
old_agent_plist
touch "$T/ctl/agent-down"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "failed update: exit $status, not 3: $out"
[ ! -e "$config_dir/install.sh" ] && [ ! -e "$daemon" ] || fail "failed update: rotation script or job installed"
called '^launchctl bootstrap system ' && fail "failed update: rotation job started"

# --- an update that fails before the old app is set aside keeps the old app and starts it again.
fresh
old_app
old_agent_plist
mkdir -p "$(dirname "$config_dir")"
: >"$config_dir"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "update fails before the app is set aside: exit $status, not 3: $out"
[ "$(cat "$app/Contents/marker" 2>/dev/null)" = old ] || fail "update fails before the app is set aside: the old app was removed"
called "^launchctl kickstart -k gui/4242/$label\$" || fail "update fails before the app is set aside: the old app was not started again"

# --- a link at the app's path is refused after the old service stopped, and the rollback does not start anything through it.
fresh
old_app
old_agent_plist
mkdir -p "$T/target/Contents"
touch "$T/ctl/link-app"
run install.sh "${install_args[@]}"
[ "$status" = 4 ] || fail "link at the app path: exit $status, not 4: $out"
[ ! -e "$app" ] && [ ! -L "$app" ] || fail "link at the app path: the link was left in place"
called '^launchctl kickstart ' && fail "link at the app path: the service was started through the link"
called "^launchctl bootstrap gui/4242 $agent\$" && fail "link at the app path: the agent was started through the link"

# --- a failure before the install wrote its own agent plist leaves the user's plist alone, even when a global one is in place.
fresh
old_app
old_agent_plist
plutil -insert Comment -string "mine" "$agent"
cp "$agent" "$T/agent.before"
cp "$agent" "$mac/Library/LaunchAgents/$label.plist"
mkdir -p "$T/target/Contents"
touch "$T/ctl/link-app"
run install.sh "${install_args[@]}"
[ "$status" = 4 ] || fail "link at the app path, global plist: exit $status, not 4: $out"
cmp -s "$agent" "$T/agent.before" || fail "link at the app path, global plist: the user's own agent plist was removed or changed"

# --- a failed first install takes away what it added, and says nothing changed (exit 1).
fresh
touch "$T/ctl/agent-down"
run install.sh "${install_args[@]}"
[ "$status" = 1 ] || fail "failed first install: exit $status, not 1: $out"
[ ! -e "$app" ] && [ ! -e "$agent" ] && [ ! -e "$daemon" ] && [ ! -e "$config_dir/install.sh" ] && [ ! -e "$config_dir/previous" ] ||
	fail "failed first install: left the app, agent, rotation job or aside folder"
called "^launchctl bootout gui/4242/$label\$" || fail "failed first install: agent not stopped"
# If the removal fails too, the exit says so.
fresh
touch "$T/ctl/agent-down" "$T/ctl/rm-fails"
run install.sh "${install_args[@]}"
[ "$status" = 4 ] || fail "failed first install, removal fails: exit $status, not 4: $out"
case "$out" in *"could not be removed"*) ;; *) fail "failed first install, removal fails: no plain message: $out" ;; esac

# --- a first install that fails after the rotation job started takes the job and its script away too.
fresh
touch "$T/ctl/rotate-fails"
run install.sh "${install_args[@]}"
[ "$status" = 1 ] || fail "first install, rotation job fails: exit $status, not 1: $out"
[ ! -e "$app" ] && [ ! -e "$agent" ] && [ ! -e "$daemon" ] && [ ! -e "$config_dir/install.sh" ] ||
	fail "first install, rotation job fails: left the app, agent, rotation job or its script"

# A failing command's own code is never taken for a meaning of the table: launchctl's 5 on a first
# install that was undone cleanly is 1.
fresh
echo 5 >"$T/ctl/kickstart-status"
run install.sh "${install_args[@]}"
[ "$status" = 1 ] || fail "first install, launchctl exits 5: exit $status, not 1: $out"
[ ! -e "$app" ] && [ ! -e "$agent" ] || fail "first install, launchctl exits 5: the app or agent was left"

# --- an update whose rotation job fails to start is rolled back whole: the old job and script return.
old_rotation() {
	mkdir -p "$config_dir"
	printf 'old script\n' >"$config_dir/install.sh"
	plutil -create xml1 "$daemon"
	plutil -insert Label -string "$label.rotate" "$daemon"
	plutil -insert Marker -string old-rotation "$daemon"
}
fresh
old_app
old_agent_plist
old_rotation
touch "$T/ctl/rotate-fails"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "update, rotation job fails: exit $status, not 3: $out"
[ "$(cat "$app/Contents/marker" 2>/dev/null)" = old ] || fail "update, rotation job fails: the old app was not put back"
[ "$(plutil -extract Marker raw -o - "$daemon" 2>/dev/null)" = old-rotation ] || fail "update, rotation job fails: the old rotation job was not restored"
[ "$(cat "$config_dir/install.sh" 2>/dev/null)" = "old script" ] || fail "update, rotation job fails: the old script copy was not restored"
[ "$(grep -c '^launchctl bootstrap system ' "$T/calls")" = 2 ] || fail "update, rotation job fails: the old rotation job was not started again"
[ ! -e "$config_dir/previous" ] || fail "update, rotation job fails: aside copy left behind"
# An update from a version that had no rotation job leaves none behind.
fresh
old_app
old_agent_plist
touch "$T/ctl/rotate-fails"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "update without a rotation job, it fails: exit $status, not 3: $out"
[ ! -e "$daemon" ] && [ ! -e "$config_dir/install.sh" ] || fail "update without a rotation job, it fails: a new job or script was left"

# If only the old rotation job cannot be put back, the old app is still started and running: exit 3, with its own message.
fresh
old_app
old_agent_plist
old_rotation
touch "$T/ctl/rotate-fails" "$T/ctl/rotate-restore-fails"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "rotation restore fails: exit $status, not 3: $out"
case "$out" in *DOWN*) fail "rotation restore fails: said the service is down: $out" ;; esac
case "$out" in *"rotation job could not be put back"*) ;; *) fail "rotation restore fails: not said what failed: $out" ;; esac
[ "$(cat "$app/Contents/marker" 2>/dev/null)" = old ] || fail "rotation restore fails: the old app was not put back"
called '^launchctl kickstart -k gui/4242/' && [ "$(grep -c '^launchctl kickstart ' "$T/calls")" = 2 ] || fail "rotation restore fails: the old app was not started"
[ -f "$config_dir/previous/rotate.plist" ] || fail "rotation restore fails: the old rotation job copy was not kept"

# --- an app that vanished from /Applications while the agent is installed is an update, not a first install.
fresh
old_agent_plist
plutil -insert Marker -string old-agent "$agent"
old_rotation
echo forever >"$T/ctl/lingers"
run install.sh "${install_args[@]}"
[ "$status" = 5 ] || fail "app gone, slow stop: exit $status, not 5: $out"
[ "$(plutil -extract Marker raw -o - "$agent" 2>/dev/null)" = old-agent ] || fail "app gone, slow stop: the user's agent plist was removed"
[ -f "$daemon" ] && [ -f "$config_dir/install.sh" ] || fail "app gone, slow stop: the rotation job or its script was removed"
called "^launchctl bootout system/" && fail "app gone, slow stop: the rotation job was stopped"
fresh
old_agent_plist
plutil -insert Marker -string old-agent "$agent"
old_rotation
touch "$T/ctl/agent-down"
run install.sh "${install_args[@]}"
# There is no old app to start, so the failed new app must not run in its place: the exit says down.
[ "$status" = 4 ] || fail "app gone, new agent down: exit $status, not 4: $out"
case "$out" in *"no old app to restore"*) ;; *) fail "app gone, new agent down: not said there was no old app: $out" ;; esac
[ ! -e "$app" ] || fail "app gone, new agent down: the failed new app was left in place"
[ "$(grep -c '^launchctl bootstrap gui/' "$T/calls")" = 1 ] || fail "app gone, new agent down: an agent was started with no old app"
[ "$(plutil -extract Marker raw -o - "$agent" 2>/dev/null)" = old-agent ] || fail "app gone, new agent down: the user's agent plist was not kept"
[ "$(plutil -extract Marker raw -o - "$daemon" 2>/dev/null)" = old-rotation ] && [ -f "$config_dir/install.sh" ] ||
	fail "app gone, new agent down: the rotation job or its script was removed"
# Only a rotation job is left of the old install: still an update.
fresh
old_rotation
touch "$T/ctl/agent-down"
run install.sh "${install_args[@]}"
[ -f "$daemon" ] && [ -f "$config_dir/install.sh" ] || fail "only a rotation job left: it was removed"

# --- the old agent plist comes back with the old app.
fresh
old_app
mkdir -p "$(dirname "$agent")"
plutil -create xml1 "$T/old.plist"
plutil -insert Label -string "$label" "$T/old.plist"
plutil -insert Marker -string old-agent "$T/old.plist"
cp "$T/old.plist" "$agent"
touch "$T/ctl/agent-down"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "plist rollback: exit $status, not 3: $out"
[ "$(plutil -extract Marker raw -o - "$agent" 2>/dev/null)" = old-agent ] || fail "plist rollback: the old agent plist was not restored"

# --- an old agent plist that was the global one stays, and the rollback starts it.
fresh
old_app
global="$mac/Library/LaunchAgents/$label.plist"
plutil -create xml1 "$global"
plutil -insert Label -string "$label" "$global"
touch "$T/ctl/agent-down"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "global plist rollback: exit $status, not 3: $out"
[ -f "$global" ] || fail "global plist rollback: the global plist is gone"
[ ! -e "$agent" ] || fail "global plist rollback: the new per-user plist was left"
called "^launchctl bootstrap gui/4242 $global\$" || fail "global plist rollback: the old agent was not started from the global plist"

# --- a plist path the owner made a FIFO or a link is never read or written as root's convenience: no hang, no copy.
run_bounded() { # runs install.sh, ends it after 20 seconds
	out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" perl -e 'alarm 20; exec @ARGV' "$deploy/install.sh" "$@" 2>&1)"
	status=$?
}
fresh
old_app
mkdir -p "$(dirname "$agent")"
mkfifo "$agent"
run_bounded "${install_args[@]}"
[ "$status" = 4 ] || fail "FIFO at the plist path: exit $status, not 4 (hang?): $out"
[ -p "$agent" ] || fail "FIFO at the plist path: the FIFO was replaced"
fresh
old_app
mkdir -p "$(dirname "$agent")"
echo secret >"$T/target"
ln -s "$T/target" "$agent"
run_bounded "${install_args[@]}"
[ "$status" = 4 ] || fail "link at the plist path: exit $status, not 4: $out"
[ -L "$agent" ] && [ "$(cat "$T/target")" = secret ] || fail "link at the plist path: the link was replaced or followed"

# --- an old app that does not stay up after the rollback is reported as down.
fresh
old_app
touch "$T/ctl/agent-down" "$T/ctl/old-down"
run install.sh "${install_args[@]}"
[ "$status" = 4 ] || fail "old app down after rollback: exit $status, not 4: $out"
case "$out" in *DOWN*) ;; *) fail "old app down after rollback: not said the service is down: $out" ;; esac

# --- an earlier install that died with the app set aside: the app is put back, then the install goes on.
fresh
mkdir -p "$config_dir/previous/iCloud MCP.app/Contents"
echo old >"$config_dir/previous/iCloud MCP.app/Contents/marker"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "leftover aside: exit $status: $out"
[ ! -e "$config_dir/previous" ] || fail "leftover aside: copy left behind"
fresh
mkdir -p "$config_dir/previous/iCloud MCP.app/Contents"
echo old >"$config_dir/previous/iCloud MCP.app/Contents/marker"
touch "$T/ctl/agent-down"
run install.sh "${install_args[@]}"
[ "$status" = 3 ] || fail "leftover aside, new agent down: exit $status, not 3: $out"
[ "$(cat "$app/Contents/marker" 2>/dev/null)" = old ] || fail "leftover aside, new agent down: the old app is not back"
fresh
mkdir -p "$config_dir/previous/iCloud MCP.app/Contents"
echo old >"$config_dir/previous/iCloud MCP.app/Contents/marker"
touch "$T/ctl/restore-fails"
run install.sh "${install_args[@]}"
[ "$status" = 4 ] || fail "leftover aside, cannot restore: exit $status, not 4: $out"
[ -e "$config_dir/previous/iCloud MCP.app/Contents/marker" ] || fail "leftover aside, cannot restore: the copy was not kept"

# --- the release downloads and the signature check carry time limits.
fresh
run install.sh "${install_args[@]}"
[ "$(grep -cE '^curl .*--max-time 300 .*--connect-timeout 20 ' "$T/calls")" = 2 ] || fail "install: a download has no time limit"
called '^cosign verify-blob --timeout 120s ' || fail "install: the signature check has no time limit"

# --- a caller reading the output through a pipe is not held up by the unlock's watchdog.
fresh
pw_file
SECONDS=0
run install.sh "${install_args[@]}"
[ "$SECONDS" -lt 6 ] || fail "password file: the caller waited ${SECONDS}s for the unlock watchdog"

# --- when the old app cannot be put back either, the exit says the service is down and keeps the copy.
fresh
old_app
touch "$T/ctl/agent-down" "$T/ctl/restore-fails"
run install.sh "${install_args[@]}"
[ "$status" = 4 ] || fail "restore fails: exit $status, not 4: $out"
case "$out" in *DOWN*) ;; *) fail "restore fails: not said the service is down: $out" ;; esac
[ "$(cat "$config_dir/previous/iCloud MCP.app/Contents/marker" 2>/dev/null)" = old ] || fail "restore fails: the old app copy was not kept"

# --- a good update deletes the old app's aside copy only once the new agent runs.
fresh
old_app
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "success with an old app: exit $status: $out"
[ ! -e "$config_dir/previous" ] || fail "success: aside copy left behind"
[ ! -e "$app/Contents/marker" ] || fail "success: old app not replaced"

# --- bad arguments are refused before anything runs. Each changes one argument of a good install.
refuse() { # test name, then the arguments that override the good ones
	local name="$1"
	shift
	fresh
	run install.sh "${install_args[@]}" "$@"
	expect_refused "$name"
	expect_untouched "$name"
}
refuse "short digest" --sha256 abc
refuse "upper-case digest" --sha256 "$(tr a-f A-F <<<"$sha")"
refuse "version with v" --version v1.2.3
refuse "relative keychain" --keychain signing.keychain-db
refuse "identity with a slash" --identity "X/CN=Y"
refuse "unknown user" --user no-such-user
refuse "root as the user" --user root
refuse "user that looks like an option" --user -u
refuse "label with a slash" --label ../evil
refuse "repo with a path" --repo a/b/c
refuse "two modes" --make-identity --rotate-audit
fresh
echo 501 >"$T/ctl/uid"
run install.sh "${install_args[@]}"
expect_refused "not root"
expect_untouched "not root"

# --- --make-identity: a failure part-way removes the half-made keychain, so it can run again.
fresh
rm "$keychain"
touch "$T/ctl/fail-import"
run install.sh --make-identity --identity "Local Signer" --keychain "$keychain"
expect_refused "make-identity with a failing import"
[ ! -e "$keychain" ] || fail "make-identity: half-made keychain left behind"
rm "$T/ctl/fail-import"
run install.sh --make-identity --identity "Local Signer" --keychain "$keychain"
[ "$status" = 0 ] || fail "make-identity after a failure: exit $status: $out"
called '^openssl req -x509 .*-days 3650 .*extendedKeyUsage=critical,codeSigning' || fail "make-identity: not a ten-year code-signing certificate"
called '^security add-trusted-cert -d -r trustRoot -p codeSign ' || fail "make-identity: certificate not trusted for code signing"
called '^security (create|unlock)-keychain .*-p' && fail "make-identity: a keychain password on the command line"

# --- --rotate-audit moves the log aside, both append-only, and starts a new one for the user.
fresh
mkdir -p "$log_dir"
echo entry >"$log_dir/audit.log"
: >"$T/flags/${log_dir//\//_}_audit.log"
run install.sh --rotate-audit --user testowner
[ "$status" = 0 ] || fail "rotate-audit: exit $status: $out"
old="$(ls "$log_dir"/audit-*.log 2>/dev/null)"
[ -n "$old" ] && [ "$(cat "$old")" = entry ] || fail "rotate-audit: old entries not kept"
[ -f "$log_dir/audit.log" ] && [ ! -s "$log_dir/audit.log" ] || fail "rotate-audit: no new empty log"
called "^chflags -h sappnd $old\$" || fail "rotate-audit: old log not append-only"
called "^install -m 0600 -o 4242 -g wheel /dev/null $log_dir/audit\.log\$" || fail "rotate-audit: new log not the user's"
called "^chflags -h sappnd $log_dir/audit\.log\$" || fail "rotate-audit: new log not append-only"
called "^launchctl kickstart -k gui/4242/$label\$" || fail "rotate-audit: service not restarted onto the new log"
new_flag="$(grep -nE "^chflags -h sappnd $log_dir/audit\\.log\$" "$T/calls" | tail -1 | cut -d: -f1)"
kick_at="$(grep -nE '^launchctl kickstart' "$T/calls" | tail -1 | cut -d: -f1)"
[ -n "$new_flag" ] && [ "$new_flag" -lt "$kick_at" ] || fail "rotate-audit: service restarted before the new log was append-only"
chown_at="$(grep -nE "^chown root:wheel $log_dir/audit\\.log\$" "$T/calls" | head -1 | cut -d: -f1)"
clear_at="$(grep -nE "^chflags -h nosappnd $log_dir/audit\\.log\$" "$T/calls" | head -1 | cut -d: -f1)"
[ -n "$chown_at" ] && [ -n "$clear_at" ] && [ "$clear_at" -lt "$chown_at" ] || fail "rotate-audit: append-only flag not cleared before the log is chowned"
fresh
mkdir -p "$log_dir" "$T/target"
echo keep >"$T/target/file"
ln -s "$T/target/file" "$log_dir/audit.log"
run install.sh --rotate-audit --user testowner
expect_refused "rotate-audit of a link"
called '^chflags ' && fail "rotate-audit of a link: changed flags"

# --- a failure mid-rotation leaves the log append-only, not unflagged.
fresh
mkdir -p "$log_dir"
echo entry >"$log_dir/audit.log"
: >"$T/flags/${log_dir//\//_}_audit.log"
: >"$T/ctl/mv-fails"
run install.sh --rotate-audit --user testowner
[ "$status" != 0 ] || fail "rotate failure: reported success"
[ "$(cat "$log_dir/audit.log")" = entry ] || fail "rotate failure: log lost"
[ -e "$T/flags/${log_dir//\//_}_audit.log" ] || fail "rotate failure: log left without the append-only flag"

# --- --rotate-audit empties a large stderr.log in place and leaves a small one, and follows no link.
fresh
mkdir -p "$log_dir"
echo entry >"$log_dir/audit.log"
head -c 11000000 /dev/zero >"$log_dir/stderr.log"
inode="$(/usr/bin/stat -f %i "$log_dir/stderr.log")"
run install.sh --rotate-audit --user testowner
[ "$status" = 0 ] || fail "rotate stderr: exit $status: $out"
[ -f "$log_dir/stderr.log" ] && [ ! -s "$log_dir/stderr.log" ] || fail "rotate stderr: large log not emptied"
[ "$(/usr/bin/stat -f %i "$log_dir/stderr.log")" = "$inode" ] || fail "rotate stderr: file replaced, not emptied in place"
fresh
mkdir -p "$log_dir"
echo entry >"$log_dir/audit.log"
echo small >"$log_dir/stderr.log"
run install.sh --rotate-audit --user testowner
[ "$(cat "$log_dir/stderr.log")" = small ] || fail "rotate stderr: small log touched"
fresh
mkdir -p "$log_dir" "$T/target"
echo entry >"$log_dir/audit.log"
head -c 11000000 /dev/zero >"$T/target/file"
ln -s "$T/target/file" "$log_dir/stderr.log"
run install.sh --rotate-audit --user testowner
[ "$(/usr/bin/stat -f %z "$T/target/file")" = 11000000 ] || fail "rotate stderr: followed a link"

# --- uninstall removes the app and the user's agent, and keeps configuration and logs.
fresh
mkdir -p "$app" "$config_dir" "$log_dir" "$(dirname "$agent")"
touch "$agent" "$mac/Library/LaunchAgents/$label.plist" "$daemon" "$config_dir/install.sh" "$log_dir/rotate.log"
run uninstall.sh --user testowner
[ "$status" = 0 ] || fail "uninstall: exit $status: $out"
[ ! -e "$daemon" ] && [ ! -e "$config_dir/install.sh" ] && [ ! -e "$log_dir/rotate.log" ] || fail "uninstall: rotation job, its script or its error log left"
called "^launchctl bootout system/$label\\.rotate\$" || fail "uninstall: rotation job not stopped"
[ ! -e "$app" ] && [ ! -e "$agent" ] && [ ! -e "$mac/Library/LaunchAgents/$label.plist" ] || fail "uninstall: app or agent left"
[ -d "$config_dir" ] && [ -d "$log_dir" ] || fail "uninstall: removed configuration or logs without --purge"
called "^launchctl bootout gui/4242/$label\$" || fail "uninstall: agent not stopped"
called '^security ' && fail "uninstall: touched the signing identity without --remove-identity"
run uninstall.sh --user testowner --purge
[ ! -e "$config_dir" ] && [ ! -e "$log_dir" ] || fail "uninstall --purge: configuration or logs left"
called "^chflags -R nosappnd $log_dir\$" || fail "uninstall --purge: append-only flags not cleared"
run uninstall.sh --user testowner --remove-identity --identity "Local Signer" --keychain "$keychain"
[ "$status" = 0 ] || fail "uninstall --remove-identity: exit $status: $out"
called '^security remove-trusted-cert -d ' || fail "uninstall --remove-identity: trust not removed"
called "^security delete-keychain $keychain\$" || fail "uninstall --remove-identity: keychain not removed"
grep -q "$keychain" <<<"$out" || fail "uninstall --remove-identity: does not say what it removes"
# A staged app that older installers left under /Applications goes too, and a link there is not followed.
fresh
mkdir -p "$app.new/Contents" "$T/target"
echo keep >"$T/target/file"
run uninstall.sh --user testowner
[ "$status" = 0 ] && [ ! -e "$app.new" ] || fail "uninstall: staged app from an older installer left: $out"
mkdir -p "$app" && ln -s "$T/target" "$app.new"
run uninstall.sh --user testowner
[ ! -e "$app.new" ] && [ ! -L "$app.new" ] && [ "$(cat "$T/target/file")" = keep ] || fail "uninstall: a link at the staged path was followed"
# The signing keychain's folder must be root's too, as install checks it.
fresh
echo "$mac/Library/Keychains" >"$T/ctl/real-owner"
run uninstall.sh --user testowner --remove-identity --identity "Local Signer" --keychain "$keychain"
expect_refused "uninstall --remove-identity from a keychain folder that is not root's"
called '^security ' && fail "uninstall --remove-identity from a keychain folder that is not root's: ran security"
[ -e "$keychain" ] || fail "uninstall --remove-identity from a keychain folder that is not root's: keychain removed"
fresh
echo 501 >"$T/ctl/uid"
mkdir -p "$app"
run uninstall.sh --user testowner
expect_refused "uninstall without root"
[ -d "$app" ] || fail "uninstall without root: removed the app"

# --- the shipped examples parse.
[ "$(plutil -extract StandardErrorPath raw -o - "$deploy/rotate.plist.example")" = "/Library/Logs/icloud-mcp/rotate.log" ] || fail "rotation job example has no root-owned error log"
plutil -lint -s "$deploy/rotate.plist.example" || fail "rotation job example does not parse"
plutil -lint -s "$deploy/launchagent.plist.example" || fail "launch agent example does not parse"
python3 -I -c 'import json,sys; json.load(open(sys.argv[1]))' "$deploy/config.example.json" || fail "config example does not parse"

if command -v shellcheck >/dev/null; then
	shellcheck "$deploy/install.sh" "$deploy/uninstall.sh" "$0" || fail "shellcheck"
fi

if [ "$failures" -gt 0 ]; then
	echo "$failures failed" >&2
	exit 1
fi
echo ok
