#!/bin/bash
# Runs deploy/install.sh and deploy/uninstall.sh for real against a temporary folder that stands
# in for the Mac, without root, network or a keychain: id says root, stat shows this user's files
# as root's, and the tools that need root, the network or a keychain are stubs that record their
# calls. Run: deploy/test/deploy_test.sh
set -uo pipefail

deploy="$(cd "$(dirname "$0")/.." && pwd)"
repo="$(dirname "$deploy")"
tmp="$(cd "$(mktemp -d)" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT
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
stub stat <<'EOF'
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
*" -d "*) cat "$T/ctl/signed.plist" ;;
esac
EOF
stub security <<'EOF'
case "$1" in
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
stub sudo <<'EOF'
[ "$1" = -u ] && shift 2
exec "$@"
EOF
stub sleep </dev/null
stub mv <<'EOF2'
[ ! -e "$T/ctl/mv-fails" ] || { echo "mv: failed" >&2; exit 1; }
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
# print finds the service for as many polls as $T/ctl/lingers holds; "forever" never lets go.
stub launchctl <<'EOF'
if [ "$1" = print ]; then
	n="$(cat "$T/ctl/lingers" 2>/dev/null || echo 0)"
	[ "$n" = forever ] && exit 0
	[ "$n" -gt 0 ] || exit 1
	echo $((n - 1)) >"$T/ctl/lingers"
fi
EOF

# --- releases: the shipped one, and one that asks for an extra entitlement.
ents="$repo/packaging/icloud-mcp.entitlements"
broad="$tmp/broad.entitlements"
sed 's|<dict>|<dict><key>com.apple.security.files.downloads.read-write</key><true/>|' "$ents" >"$broad"
make_release() { # name, entitlements
	local d="$tmp/fx/$1/icloud-mcp-1.2.3-darwin-arm64"
	mkdir -p "$d/iCloud MCP.app/Contents/MacOS"
	cp "$repo/packaging/Info.plist" "$d/iCloud MCP.app/Contents/Info.plist"
	cp "$repo/packaging/Info.plist" "$d/Info.plist"
	printf '#!/bin/sh\n' >"$d/iCloud MCP.app/Contents/MacOS/icloud-mcp"
	chmod +x "$d/iCloud MCP.app/Contents/MacOS/icloud-mcp"
	cp "$2" "$d/entitlements.plist"
	tar -czf "$tmp/fx/$1.tar.gz" -C "$tmp/fx/$1" "icloud-mcp-1.2.3-darwin-arm64"
	shasum -a 256 "$tmp/fx/$1.tar.gz" | awk '{print $1}'
}
sha="$(make_release good "$ents")"
broad_sha="$(make_release broad "$broad")"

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
called '^chown -R root:wheel .*/iCloud MCP\.app\.new$' || fail "install: app not root-owned"
called "^install -m 0600 -o 4242 -g wheel /dev/null .*/gateway-secret\$" || fail "install: secret not the user's alone"
called "^chflags -h sappnd $log_dir/audit\.log\$" || fail "install: audit log not append-only"
called "^install -m 0600 -o 4242 -g wheel /dev/null $log_dir/stderr\.log\$" || fail "install: error log not the user's alone"
[ "$(plutil -extract Label raw -o - "$daemon" 2>/dev/null)" = "$label.rotate" ] || fail "install: rotation job not in LaunchDaemons"
[ "$(plutil -extract ProgramArguments.2 raw -o - "$daemon" 2>/dev/null)" = --rotate-audit ] &&
	[ "$(plutil -extract ProgramArguments.4 raw -o - "$daemon" 2>/dev/null)" = testowner ] &&
	[ "$(plutil -extract ProgramArguments.6 raw -o - "$daemon" 2>/dev/null)" = "$label" ] || fail "install: rotation job does not rotate for the user and label"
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

# --- an old service that takes a few polls to end does not stop the install.
fresh
echo 3 >"$T/ctl/lingers"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "lingering service: exit $status: $out"
[ "$(grep -c '^launchctl print ' "$T/calls")" = 4 ] || fail "lingering service: not polled until gone"
last_print="$(grep -nE '^launchctl print ' "$T/calls" | tail -1 | cut -d: -f1)"
boot_at="$(grep -nE '^launchctl bootstrap ' "$T/calls" | head -1 | cut -d: -f1)"
[ "$last_print" -lt "$boot_at" ] || fail "lingering service: bootstrapped before it ended"

# --- one that never ends stops the install with the old app still in place.
fresh
mkdir -p "$app/Contents"
echo old >"$app/Contents/marker"
echo forever >"$T/ctl/lingers"
run install.sh "${install_args[@]}"
expect_refused "service that never ends"
[ "$(cat "$app/Contents/marker" 2>/dev/null)" = old ] || fail "service that never ends: the old app was replaced"
called '^launchctl bootstrap ' && fail "service that never ends: bootstrapped anyway"
case "$out" in *"did not stop"*) ;; *) fail "service that never ends: no plain message: $out" ;; esac
case "$out" in *"now stopped"*"install again"*) ;; *) fail "service that never ends: not said it is stopped: $out" ;; esac

# --- a wrong digest stops before anything changes.
fresh
run install.sh "${install_args[@]/$sha/$broad_sha}"
expect_refused "wrong sha256"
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

# --- a symbolic link at any path the install writes is refused, and its target left alone.
for rel in "Applications/iCloud MCP.app" "Applications/iCloud MCP.app.new" \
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
