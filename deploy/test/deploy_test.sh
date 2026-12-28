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
# $T/ctl/fail-at: a pattern; the first call that matches it fails, once.
stubs="$tmp/bin"
mkdir "$stubs"
stub() { # name; the body comes on stdin
	{
		echo '#!/bin/bash'
		echo "echo \"$1 \$*\" >>\"\$T/calls\""
		echo "[ ! -f \"\$T/ctl/fail-at\" ] || ! /usr/bin/grep -qE -- \"\$(cat \"\$T/ctl/fail-at\")\" <<<\"$1 \$*\" || { /bin/rm \"\$T/ctl/fail-at\"; exit 1; }"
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
# A directory of users and groups: $T/ds/Users/NAME/ATTRIBUTE holds a value. -plist is the one read of
# the server user's home.
stub dscl <<'EOF'
if [ "$1" = -plist ]; then
	echo "<plist version=\"1.0\"><dict><key>dsAttrTypeStandard:NFSHomeDirectory</key><array><string>$T/home</string></array></dict></plist>"
	exit
fi
ds="$T/ds"
case "$2" in
-list)
	[ "$3" != /Users ] || printf '_www %s\ntestowner 4242\nnobody -2\n' "$(cat "$T/ctl/www-uid" 2>/dev/null || echo 70)"
	[ "$3" != /Groups ] || printf '_www 70\nwheel 0\n'
	for r in "$ds$3"/*; do
		[ ! -f "$r/$4" ] || echo "${r##*/} $(cat "$r/$4")"
	done
	;;
-read)
	[ -f "$ds$3/$4" ] || exit 56
	p=""
	[ "$4" != IsHidden ] || p=dsAttrTypeNative:
	echo "$p$4: $(cat "$ds$3/$4")"
	;;
-create)
	mkdir -p "$ds$3"
	[ $# -lt 4 ] || echo "$5" >"$ds$3/$4"
	;;
-delete) /bin/rm -r "$ds$3" ;;
esac
EOF
stub sysctl <<'EOF'
echo 1
EOF
stub scutil <<'EOF'
echo test-mac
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
# The signature of a program is told by its bytes: another build, another cdhash.
stub codesign <<'EOF'
last="${*: -1}"
case " $* " in
*" --entitlements - "*)
	case "$last" in
	*.xpc) cat "$T/ctl/signed-helper.plist" ;;
	*find-my*) cat "$T/ctl/keeper-entitlements" 2>/dev/null || true ;;
	*) cat "$T/ctl/signed.plist" ;;
	esac
	;;
*" -dvvv "*)
	id=io.github.rossetv.icloud-mcp.find-my exe="$last"
	[ ! -d "$last" ] || { id="$(cat "$last/Contents/id" 2>/dev/null || echo io.github.rossetv.icloud-mcp)" exe="$last/Contents/MacOS/icloud-mcp"; }
	echo "Identifier=$id" >&2
	echo "CDHash=$(shasum "$exe" | awk '{print $1}')" >&2
	;;
*" --extract-certificates="*)
	for a; do
		case "$a" in --extract-certificates=*) cat "$last/Contents/leaf" 2>/dev/null >"${a#*=}0" || echo leaf >"${a#*=}0" ;; esac
	done
	;;
*" --verify --strict "*) [ ! -e "$last/Contents/changed" ] || exit 3 ;;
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
# The wait for the keeper's status is the one sleep that takes time, so that a status that hangs is cut.
stub sleep <<'EOF'
[ "$1" != 30 ] || exec /bin/sleep 8
EOF
stub tmutil </dev/null
# Nothing may start an app: a call is recorded and nothing opens.
stub open </dev/null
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
# Find My's keeper is a job of its own: $T/keeper-loaded says that it is loaded, and $T/ctl/keeper-stuck
# that it does not stop.
stub launchctl <<'EOF'
case "$*" in
"bootstrap system "*find-my.plist)
	[ ! -e "$T/ctl/keeper-ending" ] || [ ! -e "$T/keeper-loaded" ] || exit 37
	: >"$T/keeper-loaded"
	exit
	;;
"bootout system/io.github.rossetv.icloud-mcp.find-my")
	[ -e "$T/ctl/keeper-stuck" ] || [ -e "$T/ctl/keeper-ending" ] || rm -f "$T/keeper-loaded"
	exit
	;;
"print system/io.github.rossetv.icloud-mcp.find-my")
	if [ -e "$T/ctl/keeper-ending" ] && [ -e "$T/keeper-loaded" ]; then
		n="$(cat "$T/ctl/keeper-ending")"
		[ "$n" -gt 0 ] || { rm -f "$T/keeper-loaded" "$T/ctl/keeper-ending"; exit 1; }
		echo $((n - 1)) >"$T/ctl/keeper-ending"
	fi
	[ -e "$T/keeper-loaded" ]
	exit
	;;
"print gui/4242/com.example.wrong") exit 1 ;;
"print gui/4242") [ ! -e "$T/ctl/logged-out" ]; exit ;;
"bootstrap system "*)
	# $T/ctl/rotate-fails: the first start of the rotation job fails; the rollback's own works.
	[ ! -e "$T/ctl/rotate-fails" ] || [ "$(grep -c '^launchctl bootstrap system .*rotate' "$T/calls")" -gt 1 ] || exit 1
	# $T/ctl/rotate-restore-fails: the rollback cannot start the old rotation job again.
	[ ! -e "$T/ctl/rotate-restore-fails" ] || [ "$(grep -c '^launchctl bootstrap system .*rotate' "$T/calls")" -le 1 ] || exit 1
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
# The keeper's stand-in answers status as $T/ctl/keeper says.
key="$(printf 'A%.0s' {1..43})"
fake_keeper() { # path, build
	cat >"$1" <<EOF
#!/bin/bash
# build $2
echo "keeper \$*" >>"\$T/calls"
case "\$(cat "\$T/ctl/keeper" 2>/dev/null)" in
exits) echo "the keeper is not there" >&2; exit 4 ;;
hangs) exec /bin/sleep 60 ;;
silent) echo "Find My is on." ;;
newer) echo 'find-my-status: {"wire":2,"publicKey":"$key"}' ;;
signed-in) echo 'find-my-status: {"wire":1,"on":true,"publicKey":"$key","login":"good","history":"none"}' ;;
*) echo "Find My is on."; echo 'find-my-status: {"wire":1,"on":true,"publicKey":"$key","login":"none","history":"none"}'; echo "from the shell" ;;
esac
EOF
	chmod +x "$1"
}
# The sign-in app's archive: its program records that it ran, and is left open to the group's writing.
sign_in_name="Find My Sign-In.app"
make_archive() { # output, build, more entries of the archive
	local d="$tmp/fx/archive-$2" out="$1"
	mkdir -p "$d/$sign_in_name/Contents/MacOS"
	# shellcheck disable=SC2016 # the stand-in expands its own arguments
	printf '#!/bin/sh\necho "sign-in-app ran" >>"$T/calls"\n# build %s\n' "$2" >"$d/$sign_in_name/Contents/MacOS/find-my-sign-in"
	chmod 0775 "$d/$sign_in_name/Contents/MacOS/find-my-sign-in" "$d/$sign_in_name/Contents"
	shift 2
	tar -czf "$out" -C "$d" "$sign_in_name" "$@"
}
make_release() { # name, entitlements, the helper's (none: no helper), the keeper (build, none or link), the archive (none or link)
	local d="$tmp/fx/$1/icloud-mcp-1.2.3-darwin-arm64"
	mkdir -p "$d/iCloud MCP.app/Contents/MacOS"
	cp "$repo/packaging/Info.plist" "$d/iCloud MCP.app/Contents/Info.plist"
	plutil -replace CFBundleShortVersionString -string 1.2.3 "$d/iCloud MCP.app/Contents/Info.plist"
	cp "$d/iCloud MCP.app/Contents/Info.plist" "$d/Info.plist"
	printf '#!/bin/sh\n' >"$d/iCloud MCP.app/Contents/MacOS/icloud-mcp"
	chmod +x "$d/iCloud MCP.app/Contents/MacOS/icloud-mcp"
	cp "$2" "$d/entitlements.plist"
	if [ -n "${3:-}" ]; then
		mkdir -p "$d/iCloud MCP.app/$helper_path/Contents/MacOS"
		printf '#!/bin/sh\n' >"$d/iCloud MCP.app/$helper_path/Contents/MacOS/photo-helper"
		chmod +x "$d/iCloud MCP.app/$helper_path/Contents/MacOS/photo-helper"
		cp "$3" "$d/photo-helper.entitlements.plist"
	fi
	case "${4:-A}" in
	none) ;;
	link) ln -s /usr/bin/true "$d/find-my-keeper" ;;
	*) fake_keeper "$d/find-my-keeper" "${4:-A}" ;;
	esac
	local build=A
	[ "${4:-}" != B ] || build=B
	case "${5:-}" in
	none) ;;
	link) ln -s /etc/hosts "$d/find-my-sign-in.tar.gz" ;;
	*) make_archive "$d/find-my-sign-in.tar.gz" "$build" ;;
	esac
	tar -czf "$tmp/fx/$1.tar.gz" -C "$tmp/fx/$1" "icloud-mcp-1.2.3-darwin-arm64"
	shasum -a 256 "$tmp/fx/$1.tar.gz" | awk '{print $1}'
}
sha="$(make_release good "$ents" "$helper_ents")"
broad_sha="$(make_release broad "$broad" "$helper_ents")"
broad_helper_sha="$(make_release broad-helper "$ents" "$broad_helper")"
alone_sha="$(make_release no-helper "$ents")"
next_sha="$(make_release next "$ents" "$helper_ents" B)"
no_keeper_sha="$(make_release no-keeper "$ents" "$helper_ents" none)"
link_keeper_sha="$(make_release link-keeper "$ents" "$helper_ents" link)"
no_archive_sha="$(make_release no-archive "$ents" "$helper_ents" A none)"
link_archive_sha="$(make_release link-archive "$ents" "$helper_ents" A link)"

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
	keeper="$mac/Library/PrivilegedHelperTools/$label.find-my"
	keeper_plist="$mac/Library/LaunchDaemons/$label.find-my.plist"
	keeper_req="$config_dir/find-my-keeper.req"
	data="$mac/private/var/db/icloud-mcp-find-my"
	mkdir -p "$T/ctl" "$T/flags" "$T/home/Library" "$mac/Applications" "$mac/Library/LaunchAgents" "$mac/Library/LaunchDaemons" "$mac/Library/Keychains" "$mac/Library/Logs" "$mac/private/var/db"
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
run_bounded_early() { out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" perl -e 'alarm 60; exec @ARGV' "$deploy/install.sh" "$@" 2>&1)"; status=$?; }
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
run_bounded() { # runs install.sh, ends it after 60 seconds
	out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" perl -e 'alarm 60; exec @ARGV' "$deploy/install.sh" "$@" 2>&1)"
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
out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" "$deploy/install.sh" "${install_args[@]}" 2>&1; echo "$SECONDS" >"$T/ended")"
held=$((SECONDS - $(cat "$T/ended")))
[ "$held" -lt 5 ] || fail "password file: the caller was held ${held}s after the install ended, by the unlock watchdog"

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

# --- Find My. Never turned on: the program and the requirement lie there, and nothing else is made.
set_find_my() { # true or false
	mkdir -p "$config_dir"
	printf '{"listen": null, "find_my": {"on": %s}}\n' "$1" >"$config_dir/config.json"
}
no_find_my_made() { # test name
	[ ! -e "$keeper_plist" ] && [ ! -e "$data" ] && [ ! -e "$T/ds" ] && [ ! -e "$log_dir/find-my.log" ] &&
		[ ! -e "$log_dir/find-my-requests.log" ] || fail "$1: a user, folder, log or daemon was made"
	called '^(dscl \. -create|tmutil|keeper) ' && fail "$1: made or asked something for Find My"
}
grep -q "^const Wire = $(sed -n 's/^keeper_wire=//p' "$deploy/install.sh")\$" "$repo/internal/findmy/findmy.go" ||
	fail "the installer's wire version is not findmy.Wire"
fresh
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "find my never on: exit $status: $out"
no_find_my_made "find my never on"
grep -q '^# build A$' "$keeper" || fail "find my never on: the keeper is not in place"
[ "$(stat -f %Lp "$keeper")" = 755 ] && [ "$(stat -f %Lp "$keeper_req")" = 644 ] || fail "find my never on: keeper or requirement has the wrong mode"
unlock_at="$(grep -n '^security unlock-keychain' "$T/calls" | cut -d: -f1)"
sign_at="$(grep -n "^codesign --force --options runtime --timestamp=none --identifier $label.find-my -s Local Signer .*/find-my-keeper\$" "$T/calls" | cut -d: -f1)"
lock_at="$(grep -n '^security lock-keychain' "$T/calls" | cut -d: -f1)"
[ -n "$sign_at" ] && [ "$unlock_at" -lt "$sign_at" ] && [ "$sign_at" -lt "$lock_at" ] ||
	fail "keeper not signed, with no entitlements and its own identifier, in the app's unlock"
leaf="$(echo leaf | shasum -a 1 | awk '{print $1}')"
requirement() { # identifier, the signed program's executable
	echo "identifier \"$1\" and certificate leaf = H\"$leaf\" and cdhash H\"$(shasum "$2" | awk '{print $1}')\""
}
first_req="$(cat "$keeper_req")"
[ "$first_req" = "$(requirement "$label.find-my" "$keeper")" ] || fail "requirement does not name identifier, certificate and build: $first_req"
called '^codesign --verify -R=identifier ' || fail "the requirement is not tried against the program"
# An update of a Mac that never turned it on, to a new build, changes the requirement and still makes nothing.
: >"$T/calls"
echo "$tmp/fx/next.tar.gz" >"$T/ctl/release"
run install.sh "${install_args[@]/$sha/$next_sha}"
[ "$status" = 0 ] || fail "update, find my never on: exit $status: $out"
no_find_my_made "update, find my never on"
[ "$(cat "$keeper_req")" != "$first_req" ] && [ "$(cat "$keeper_req")" = "$(requirement "$label.find-my" "$keeper")" ] ||
	fail "a new build does not change the requirement"

# --- turned on: the user, the folder, the logs and the daemon are made, once.
daemon_arguments() { # test name
	local want
	want="$(printf '%s\n' "$keeper" serve --user-id 4242 --app "$(requirement "$label" "$app/Contents/MacOS/icloud-mcp")" \
		--commands "$(requirement "$label.find-my" "$keeper")")"
	[ "$(plutil -extract ProgramArguments raw -o - "$keeper_plist")" = 8 ] &&
		[ "$(for i in 0 1 2 3 4 5 6 7; do plutil -extract "ProgramArguments.$i" raw -o - "$keeper_plist"; done)" = "$want" ] ||
		fail "$1: ProgramArguments are not the contract's: $(plutil -p "$keeper_plist")"
}
# Nothing for a missing key: macOS 15's plutil prints its complaint to standard output.
plist_value() {
	local value
	value="$(plutil -extract "$1" raw -o - "$keeper_plist" 2>/dev/null)" && printf '%s\n' "$value"
}
fresh
set_find_my true
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "find my on: exit $status: $out"
daemon_arguments "find my on"
[ "$(plist_value StartInterval)" = 300 ] && [ "$(plist_value UserName)" = _icloudmcp ] && [ "$(plist_value GroupName)" = _icloudmcp ] &&
	[ "$(plist_value Umask)" = 63 ] && [ "$(plist_value ExitTimeOut)" = 45 ] && [ "$(plist_value StandardErrorPath)" = "$log_dir/find-my.log" ] &&
	[ -z "$(plist_value KeepAlive)" ] && [ "$(plutil -convert json -o - "$keeper_plist" | python3 -I -c 'import json,sys; print(sorted(json.load(sys.stdin)["MachServices"]))')" = "['$label.find-my', '$label.find-my.commands']" ] ||
	fail "find my on: the daemon's plist: $(plutil -p "$keeper_plist")"
[ -e "$T/keeper-loaded" ] || fail "find my on: daemon not loaded"
called "^sudo -u #4242 $keeper status\$" || fail "find my on: the keeper's status not asked as the server's user"
for a in "UniqueID 499" "PrimaryGroupID 499" "UserShell /usr/bin/false" "NFSHomeDirectory /var/empty" "Password *" "IsHidden 1"; do
	[ "$(cat "$T/ds/Users/_icloudmcp/${a%% *}" 2>/dev/null)" = "${a#* }" ] || fail "find my on: user's $a"
done
[ "$(cat "$T/ds/Groups/_icloudmcp/PrimaryGroupID")" = 499 ] || fail "find my on: group"
[ "$(stat -f %Lp "$data")" = 700 ] || fail "find my on: folder open to others"
called "^chown _icloudmcp:_icloudmcp $data\$" || fail "find my on: folder not the keeper's"
called "^tmutil addexclusion $data\$" || fail "find my on: folder not left out of Time Machine"
called "^install -m 0600 -o _icloudmcp -g _icloudmcp /dev/null $log_dir/find-my-requests\\.log\$" || fail "find my on: request log not the keeper's"
called "^chflags -h sappnd $log_dir/find-my-requests\\.log\$" || fail "find my on: request log not append-only"
[ -f "$log_dir/find-my.log" ] || fail "find my on: no log"
cp "$keeper_plist" "$T/plist.first"
: >"$T/calls"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "find my on, again: exit $status: $out"
called '^(dscl \. -create|install -m 0600 -o _icloudmcp) ' && fail "find my on, again: made the user or a log again"
cmp -s "$keeper_plist" "$T/plist.first" || fail "find my on, again: another plist"

# --- off again: the same job, loaded, that nothing wakes, and it is still asked.
set_find_my false
: >"$T/calls"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "find my off: exit $status: $out"
[ -e "$T/keeper-loaded" ] && [ -z "$(plist_value StartInterval)" ] || fail "find my off: not loaded without StartInterval"
daemon_arguments "find my off"
called "^sudo -u #4242 $keeper status\$" || fail "find my off: status not asked"
called '^dscl \. -create' && fail "find my off: made a user"

# --- an id that is taken is passed over.
fresh
set_find_my true
echo 499 >"$T/ctl/www-uid"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] && [ "$(cat "$T/ds/Users/_icloudmcp/UniqueID")" = 498 ] || fail "taken id: not the next one down: $out"

# --- a user of that name that is not ours is left alone and stops the install.
make_ds_user() { # attribute and value to spoil it with
	local a
	mkdir -p "$T/ds/Users/_icloudmcp" "$T/ds/Groups/_icloudmcp"
	for a in "UniqueID 499" "PrimaryGroupID 499" "UserShell /usr/bin/false" "NFSHomeDirectory /var/empty" "Password *" "IsHidden 1" "$@"; do
		echo "${a#* }" >"$T/ds/Users/_icloudmcp/${a%% *}"
	done
	echo 499 >"$T/ds/Groups/_icloudmcp/PrimaryGroupID"
	echo '*' >"$T/ds/Groups/_icloudmcp/Password"
}
for spoiled in "UserShell /bin/zsh" "Password ********" "NFSHomeDirectory /Users/someone" "UniqueID 501" "IsHidden 0" "PrimaryGroupID 20"; do
	fresh
	set_find_my true
	make_ds_user "$spoiled"
	run "install.sh" "${install_args[@]}"
	[ "$status" = 1 ] || fail "foreign user ($spoiled): exit $status, not 1: $out"
	case "$out" in *"is not the one this installer makes"*) ;; *) fail "foreign user ($spoiled): no plain message: $out" ;; esac
	called '^(dscl \. -(create|delete)|tmutil) ' && fail "foreign user ($spoiled): changed it"
	[ ! -e "$keeper_plist" ] || fail "foreign user ($spoiled): daemon left"
done

# --- a user that could only be half made goes again, so a later run can make it.
fresh
set_find_my true
echo '^dscl \. -create /Users/_icloudmcp UserShell' >"$T/ctl/fail-at"
run install.sh "${install_args[@]}"
[ "$status" = 1 ] && [ ! -e "$T/ds/Users/_icloudmcp" ] && [ ! -e "$T/ds/Groups/_icloudmcp" ] || fail "half-made user: left behind: $status $out"

# --- an update with Find My on, on a Mac that has it: whatever fails after the stop, both old programs,
# the daemon and the requirement come back.
old_find_my() { # an installed app and keeper, told apart from the new ones
	old_app
	old_agent_plist
	set_find_my true
	make_ds_user
	mkdir -p "$(dirname "$keeper")"
	echo old-keeper >"$keeper"
	echo old-requirement >"$keeper_req"
	plutil -create xml1 "$keeper_plist"
	plutil -insert Marker -string old-daemon "$keeper_plist"
	: >"$T/keeper-loaded"
}
expect_old_back() { # test name
	[ "$status" = 3 ] || fail "$1: exit $status, not 3: $out"
	[ "$(cat "$app/Contents/marker" 2>/dev/null)" = old ] || fail "$1: the old app is not back"
	[ "$(cat "$keeper" 2>/dev/null)" = old-keeper ] || fail "$1: the old keeper is not back"
	[ "$(cat "$keeper_req" 2>/dev/null)" = old-requirement ] || fail "$1: the old requirement is not back"
	[ "$(plist_value Marker)" = old-daemon ] || fail "$1: the old daemon's plist is not back"
	[ -e "$T/keeper-loaded" ] || fail "$1: the old keeper is not loaded"
	[ ! -e "$config_dir/previous" ] || fail "$1: aside copy left behind"
}
for step in '^mv -h .*/Applications/iCloud MCP\.app ' '^mv -h .*/PrivilegedHelperTools/' '^mv -h .*find-my\.plist ' \
	'^mv -h .*/find-my-keeper\.req ' '^mv -h .*/stage/find-my-keeper ' '^install -m 0644 .*find-my-keeper\.req$' \
	'^chflags -h sappnd .*audit\.log$' '^launchctl bootstrap gui' '^chown _icloudmcp' '^install -m 0644 .*LaunchDaemons/.*find-my\.plist$' \
	'^launchctl bootstrap system .*find-my\.plist' '^launchctl bootstrap system .*rotate'; do
	fresh
	old_find_my
	echo "$step" >"$T/ctl/fail-at"
	run install.sh "${install_args[@]}"
	[ ! -e "$T/ctl/fail-at" ] || fail "failure at $step: the step was never reached"
	expect_old_back "failure at $step"
done
# A keeper that exits, hangs, says nothing or is of another version is a failure like the app's.
for how in exits hangs silent newer; do
	fresh
	old_find_my
	echo "$how" >"$T/ctl/keeper"
	run install.sh "${install_args[@]}"
	expect_old_back "keeper that $how"
done
# A keeper that does not stop: nothing changed.
fresh
old_find_my
touch "$T/ctl/keeper-stuck"
run install.sh "${install_args[@]}"
[ "$status" = 5 ] && [ "$(cat "$keeper")" = old-keeper ] && [ "$(cat "$app/Contents/marker")" = old ] ||
	fail "keeper that does not stop: exit $status, or something changed: $out"
# A keeper still ending after the wait does not count as started: it is started once it has gone.
fresh
old_find_my
echo 60 >"$T/ctl/keeper-ending"
run install.sh "${install_args[@]}"
[ "$status" = 5 ] && [ -e "$T/keeper-loaded" ] && [ ! -e "$T/ctl/keeper-ending" ] ||
	fail "keeper that is slow to end: exit $status, or it was left to end: $out"
# A keeper that cannot be put back is down, and the exit says so.
fresh
old_find_my
echo exits >"$T/ctl/keeper"
echo '^mv -f -h .*/previous/find-my-keeper ' >"$T/ctl/fail-at"
run install.sh "${install_args[@]}"
[ "$status" = 4 ] || fail "keeper cannot be put back: exit $status, not 4: $out"
[ "$(cat "$config_dir/previous/find-my-keeper" 2>/dev/null)" = old-keeper ] || fail "keeper cannot be put back: its copy is gone"

# --- a first install with Find My on whose keeper fails takes both programs away.
fresh
set_find_my true
echo exits >"$T/ctl/keeper"
run install.sh "${install_args[@]}"
[ "$status" = 1 ] || fail "first install, keeper exits: exit $status, not 1: $out"
[ ! -e "$app" ] && [ ! -e "$keeper" ] && [ ! -e "$keeper_plist" ] && [ ! -e "$keeper_req" ] && [ ! -e "$T/keeper-loaded" ] ||
	fail "first install, keeper exits: left something of the programs"

# --- a release without the keeper, with a link for it, or one that keeps entitlements is refused.
for bad in "no-keeper $no_keeper_sha" "link-keeper $link_keeper_sha"; do
	fresh
	echo "$tmp/fx/${bad% *}.tar.gz" >"$T/ctl/release"
	run install.sh "${install_args[@]/$sha/${bad#* }}"
	expect_refused "release ${bad% *}"
	case "$out" in *"missing the Find My keeper"*) ;; *) fail "release ${bad% *}: no plain message: $out" ;; esac
	expect_untouched "release ${bad% *}"
done
fresh
old_app
cp "$broad" "$T/ctl/keeper-entitlements"
run install.sh "${install_args[@]}"
[ "$status" = 1 ] && [ "$(cat "$app/Contents/marker")" = old ] && [ ! -e "$keeper" ] || fail "keeper with an entitlement: exit $status: $out"
called '^launchctl bootout' && fail "keeper with an entitlement: stopped the service"

# --- links at the keeper's paths are refused.
for rel in "Library/PrivilegedHelperTools/$label.find-my" "Library/LaunchDaemons/$label.find-my.plist" \
	"Library/Application Support/icloud-mcp/find-my-keeper.req" "private/var/db/icloud-mcp-find-my" \
	"Library/Logs/icloud-mcp/find-my-requests.log" "Library/Logs/icloud-mcp/find-my.log"; do
	fresh
	mkdir -p "$(dirname "$mac/$rel")" "$T/target"
	ln -s "$T/target" "$mac/$rel"
	run install.sh "${install_args[@]}"
	expect_refused "link at $rel"
	[ ! -e "$app" ] && [ -z "$(ls "$T/target")" ] || fail "link at $rel: something was written"
done

# --- what is printed for the laptop: the code, exact, and no address or command to copy from here.
code_start="1.2.3/$key"
expect_code() { # test name, user@host
	[ "$(grep -F -- "$key" <<<"$out")" = "$code_start/$2" ] || fail "$1: not the code: $out"
	case "$out" in *://* | *curl* | *"./"* | *"--key"*) fail "$1: an address or a command is printed: $out" ;; esac
}

# --- --find-my, from the installed copy of the script with nothing beside it.
installed() { # a Mac with the app and Find My's keeper, not yet turned on
	fresh
	run install.sh "${install_args[@]}"
	[ "$status" = 0 ] || fail "installed: exit $status: $out"
	: >"$T/calls"
}
enable() {
	out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" "$config_dir/install.sh" --find-my --user testowner 2>&1)"
	status=$?
}
installed
enable
[ "$status" = 1 ] || fail "--find-my while off: exit $status, not 1: $out"
no_find_my_made "--find-my while off"
set_find_my true
enable
[ "$status" = 0 ] || fail "--find-my: exit $status: $out"
daemon_arguments "--find-my"
[ "$(plist_value StartInterval)" = 300 ] || fail "--find-my: no StartInterval"
expect_code "--find-my" testowner@test-mac.local
kick_at="$(grep -n "^launchctl kickstart -k gui/4242/$label\$" "$T/calls" | cut -d: -f1)"
status_at="$(grep -n "^keeper status" "$T/calls" | cut -d: -f1)"
[ -n "$kick_at" ] && [ -n "$status_at" ] && [ "$status_at" -lt "$kick_at" ] || fail "--find-my: app not restarted after the keeper answered"
called '^launchctl bootout gui/' && fail "--find-my: stopped the app before it restarts it"
set_find_my false
: >"$T/calls"
enable
[ "$status" = 0 ] && [ -e "$T/keeper-loaded" ] && [ -z "$(plist_value StartInterval)" ] || fail "--find-my off: $status $out"
case "$out" in *"Find My is off"*) ;; *) fail "--find-my off: not said: $out" ;; esac
# A keeper that fails: exit 6, the app never stopped, and what was there before comes back.
for how in exits hangs silent; do
	installed
	set_find_my true
	echo "$how" >"$T/ctl/keeper"
	enable
	[ "$status" = 6 ] || fail "--find-my, keeper that $how: exit $status, not 6: $out"
	[ ! -e "$keeper_plist" ] && [ ! -e "$T/keeper-loaded" ] || fail "--find-my, keeper that $how: the new daemon was left"
	called '^launchctl (bootout|kickstart|bootstrap) (-k )?gui/' && fail "--find-my, keeper that $how: touched the app"
done
installed
set_find_my true
plutil -create xml1 "$keeper_plist"
plutil -insert Marker -string old-daemon "$keeper_plist"
echo old-requirement >"$keeper_req"
echo exits >"$T/ctl/keeper"
enable
[ "$status" = 6 ] && [ "$(plist_value Marker)" = old-daemon ] && [ -e "$T/keeper-loaded" ] && [ "$(cat "$keeper_req")" = old-requirement ] ||
	fail "--find-my over an old daemon fails: it was not put back: $status $out"
case "$out" in *"so does Find My's keeper"*) ;; *) fail "--find-my over an old daemon fails: not said that it runs: $out" ;; esac

# --- the code names this Mac as --host says; a name that could be more than a name is refused.
enable_as() { # --host's value
	out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" "$config_dir/install.sh" --find-my --user testowner --host "$1" 2>&1)"
	status=$?
}
installed
set_find_my true
for host in server.example.com 192.0.2.7; do
	enable_as "$host"
	expect_code "--host $host" "testowner@$host"
done
for host in -oProxyCommand=x 'a b' 'a;b' 'a/b' 'sam@server' "$(printf 'h%.0s' {1..201})"; do
	: >"$T/calls"
	enable_as "$host"
	[ "$status" = 2 ] || fail "--host '$host': exit $status, not 2: $out"
	called '^(launchctl|install|chown|chflags) ' && fail "--host '$host': changed something"
done
plutil -replace CFBundleShortVersionString -string 1.2.3-4-gabc "$app/Contents/Info.plist"
enable
case "$status $out" in "0 "*"no released sign-in app"*) ;; *) fail "--find-my, unreleased build: $status $out" ;; esac
case "$out" in *"$key"*) fail "--find-my, unreleased build: a code all the same: $out" ;; esac

# --- --find-my approves only the app the installer put there: whole, root's, and signed with the
# keeper's certificate.
spoil_id() { echo com.example.other >"$app/Contents/id"; }
spoil_leaf() { echo another >"$app/Contents/leaf"; }
spoil_seal() { : >"$app/Contents/changed"; }
spoil_app_owner() { echo "$app" >"$T/ctl/real-owner"; }
for spoil in spoil_id spoil_leaf spoil_seal spoil_app_owner; do
	installed
	set_find_my true
	"$spoil"
	enable
	[ "$status" = 1 ] || fail "--find-my, $spoil: exit $status, not 1: $out"
	case "$out" in *"is not the app this installer put there: install again"*) ;; *) fail "--find-my, $spoil: no plain message: $out" ;; esac
	no_find_my_made "--find-my, $spoil"
	called '^(launchctl|install|chown|chflags) ' && fail "--find-my, $spoil: changed something"
done

# --- a config the app cannot read stops --find-my before anything changes: plutil, which reads the
# setting, lets these through.
for bad in '{"find_my": {"on": true,}}' '{"find_my": {"on": true}, /* mine */ "listen": null}' \
	'{"find_my": {"on": true, "familly": true}}' '{"find_my": {"on": "true"}}'; do
	installed
	printf '%s\n' "$bad" >"$config_dir/config.json"
	enable
	[ "$status" = 1 ] || fail "--find-my, config $bad: exit $status, not 1: $out"
	case "$out" in *"cannot read $config_dir/config.json: correct it"*) ;; *) fail "--find-my, config $bad: file not named: $out" ;; esac
	no_find_my_made "--find-my, config $bad"
	called '^(launchctl|install|chown|chflags) ' && fail "--find-my, config $bad: changed something"
done
# An app that is not up after the restart is said to be down, not set up.
installed
set_find_my true
: >"$T/ctl/agent-down"
enable
[ "$status" = 4 ] || fail "--find-my, app stays down: exit $status, not 4: $out"
case "$out" in *"the app is not running"*"$config_dir/config.json"*) ;; *) fail "--find-my, app stays down: not said: $out" ;; esac
case "$out" in *"Find My is set up"*) fail "--find-my, app stays down: said it is set up" ;; esac

# --- the attack script as root without --root does nothing: as root it would stop the keeper.
fresh
out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" "$deploy/test/find-my-attack.sh" 2>&1)"
status=$?
[ "$status" = 2 ] || fail "attack with sudo, without --root: exit $status, not 2: $out"
case "$out" in *"run it without sudo"*) ;; *) fail "attack with sudo, without --root: not said: $out" ;; esac
called '^launchctl ' && fail "attack with sudo, without --root: steered a job"

# --- the attack script's verdicts, each on a keeper that answers as told: only the functions of the
# attempts are run, since the whole script would knock on this Mac's real doors and debug a program.
attack() { # the function, the keeper; output in $out
	# shellcheck disable=SC2016 # the inner shell expands its arguments
	out="$(T="$T" PATH="$stubs:$PATH" /bin/bash -c 'set -uo pipefail
		eval "$(sed -n "/^held_n=0/,/^tmp=/p; /^turned_away()/,/^}/p; /^$2()/,/^}/p" "$1")"
		keeper="$3" label=io.github.rossetv.icloud-mcp.find-my keeper_user=_icloudmcp data_dir="$T/none" request_log="$T/none"
		"$2"' sh "$deploy/test/find-my-attack.sh" "$1" "$2" 2>&1)"
}
# A keeper that is not there saw nothing of the unreadable login, so nothing got through.
fresh
echo exits >"$T/ctl/keeper"
fake_keeper "$T/keeper" A
attack attack_commands "$T/keeper"
case "$out" in *OPEN*) fail "attack, keeper down: said a way in is open: $out" ;; esac
case "$out" in *"not tried  [L1] an unreadable sealed login"*"gave no answer"*) ;; *) fail "attack, keeper down: the unreadable login not said as not tried: $out" ;; esac

# An older build that ends with 1 may have reached the keeper.
fresh
fake_keeper "$T/keeper" A
# shellcheck disable=SC2016 # the stand-in expands its own arguments
printf '#!/bin/bash\n[ "$1" != version ] || { echo old; exit; }\nexit 1\n' >"$T/old-keeper"
chmod +x "$T/old-keeper"
ICLOUD_MCP_OLD_KEEPER="$T/old-keeper" attack attack_root "$T/keeper"
case "$out" in *"an older build of the keeper is refused (it ended with 1, so it may have been answered: look at"*) ;; *) fail "attack, older build ends with 1: not said to look at it: $out" ;; esac

# --- --find-my with a label no service was installed under stops before it changes anything.
installed
set_find_my true
out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" "$config_dir/install.sh" --find-my --user testowner --label com.example.wrong 2>&1)"
status=$?
[ "$status" = 1 ] || fail "--find-my, wrong label: exit $status, not 1: $out"
case "$out" in *"no service com.example.wrong for testowner: pass the --label you installed with"*) ;; *) fail "--find-my, wrong label: label not named: $out" ;; esac
no_find_my_made "--find-my, wrong label"
called '^(launchctl (bootout|kickstart|bootstrap)|install|chown|chflags) ' && fail "--find-my, wrong label: changed something"
# A service that is installed and not loaded is not mistaken for that.
installed
set_find_my true
rm -f "$T/booted"
enable
case "$out" in *"no service "*) fail "--find-my, service not loaded: a right install was refused: $out" ;; esac

# --- --find-my while the server's user is not logged in sets Find My up and blames nothing.
installed
set_find_my true
rm -f "$T/booted"
: >"$T/ctl/logged-out"
enable
[ "$status" = 0 ] || fail "--find-my, user not logged in: exit $status, not 0: $out"
case "$out" in *"testowner is not logged in"*"$code_start/testowner@test-mac.local"*) ;; *) fail "--find-my, user not logged in: not said, or no code: $out" ;; esac
case "$out" in *config.json*) fail "--find-my, user not logged in: blamed the config: $out" ;; esac

# --- an update of a Mac with Find My on and no login says how to sign in, and only then.
installed
set_find_my true
run install.sh "${install_args[@]}"
case "$status $out" in "0 "*"installed iCloud MCP.app"*"$code_start/testowner@test-mac.local"*) ;; *) fail "update that turns Find My on: no code: $status $out" ;; esac
echo signed-in >"$T/ctl/keeper"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] || fail "update, signed in: exit $status: $out"
case "$out" in *"$code_start"*) fail "update, signed in: asked to sign in: $out" ;; esac

# --- --find-my refuses a link at any path it writes, and leaves its target alone.
for rel in "private/var/db/icloud-mcp-find-my" "Library/Logs/icloud-mcp/find-my.log" \
	"Library/Logs/icloud-mcp/find-my-requests.log" "Library/LaunchDaemons/$label.find-my.plist"; do
	installed
	set_find_my true
	echo keep >"$T/target"
	ln -s "$T/target" "$mac/$rel"
	enable
	[ "$status" = 1 ] || fail "--find-my, link at $rel: exit $status, not 1: $out"
	case "$out" in *"is a symbolic link"*) ;; *) fail "--find-my, link at $rel: not said: $out" ;; esac
	[ "$(cat "$T/target")" = keep ] || fail "--find-my, link at $rel: its target was written"
	called '^(dscl \. -create|launchctl|install|chown|chflags) ' && fail "--find-my, link at $rel: changed something"
done

# --- a group of the keeper's name with an id of a person's, or a password, is left alone.
for spoiled in "PrimaryGroupID 501" "Password ********"; do
	fresh
	set_find_my true
	mkdir -p "$T/ds/Groups/_icloudmcp"
	echo 499 >"$T/ds/Groups/_icloudmcp/PrimaryGroupID"
	echo '*' >"$T/ds/Groups/_icloudmcp/Password"
	echo "${spoiled#* }" >"$T/ds/Groups/_icloudmcp/${spoiled%% *}"
	run install.sh "${install_args[@]}"
	[ "$status" = 1 ] || fail "foreign group ($spoiled): exit $status, not 1: $out"
	case "$out" in *"is not the one this installer makes"*) ;; *) fail "foreign group ($spoiled): no plain message: $out" ;; esac
	called '^(dscl \. -(create|delete)|tmutil) ' && fail "foreign group ($spoiled): changed it"
done

# --- the request log is rotated with the audit log, and a large find-my.log emptied.
fresh
mkdir -p "$log_dir"
echo entry >"$log_dir/audit.log"
echo request >"$log_dir/find-my-requests.log"
head -c 11000000 /dev/zero >"$log_dir/find-my.log"
: >"$T/flags/${log_dir//\//_}_find-my-requests.log"
run install.sh --rotate-audit --user testowner
[ "$status" = 0 ] || fail "rotate find-my logs: exit $status: $out"
old="$(ls "$log_dir"/find-my-requests-*.log 2>/dev/null)"
[ -n "$old" ] && [ "$(cat "$old")" = request ] && [ ! -s "$log_dir/find-my-requests.log" ] || fail "rotate find-my logs: request log not moved aside"
called "^chflags -h sappnd $old\$" || fail "rotate find-my logs: old log not append-only"
called "^chflags -h sappnd $log_dir/find-my-requests\\.log\$" || fail "rotate find-my logs: new log not append-only"
called "^install -m 0600 -o _icloudmcp -g _icloudmcp /dev/null $log_dir/find-my-requests\\.log\$" || fail "rotate find-my logs: new log not the keeper's"
[ ! -s "$log_dir/find-my.log" ] || fail "rotate find-my logs: large log not emptied"

# --- uninstall takes the daemon and the programs, keeps what Find My holds; --purge removes that, then the user.
installed
set_find_my true
enable
: >"$T/calls"
run uninstall.sh --user testowner
[ "$status" = 0 ] || fail "uninstall with find my: exit $status: $out"
[ ! -e "$keeper" ] && [ ! -e "$keeper_plist" ] && [ ! -e "$keeper_req" ] && [ ! -e "$T/keeper-loaded" ] || fail "uninstall: keeper, plist or requirement left"
[ -d "$data" ] && [ -d "$T/ds/Users/_icloudmcp" ] || fail "uninstall: removed Find My's data or user without --purge"
case "$out" in *"kept: the Find My login and history"*"--purge"*) ;; *) fail "uninstall: not said what is kept: $out" ;; esac
: >"$T/calls"
run uninstall.sh --user testowner --purge
[ "$status" = 0 ] && [ ! -e "$data" ] && [ ! -e "$T/ds/Users/_icloudmcp" ] && [ ! -e "$T/ds/Groups/_icloudmcp" ] || fail "purge: left something: $out"
folder_at="$(grep -n "^rm -rf $data\$" "$T/calls" | cut -d: -f1)"
user_at="$(grep -n '^dscl \. -delete /Users/_icloudmcp$' "$T/calls" | cut -d: -f1)"
[ -n "$folder_at" ] && [ -n "$user_at" ] && [ "$folder_at" -lt "$user_at" ] || fail "purge: the user went before its folder"
case "$out" in *"history cannot be read any more"*) ;; *) fail "purge: not said what is lost: $out" ;; esac
# A user that cannot be removed is said, and the rest goes.
installed
set_find_my true
enable
echo '^dscl \. -delete /Users/' >"$T/ctl/fail-at"
run uninstall.sh --user testowner --purge
[ "$status" = 1 ] && [ ! -e "$data" ] && [ ! -e "$config_dir" ] || fail "purge, user stays: $status $out"
case "$out" in *"could not be removed"*) ;; *) fail "purge, user stays: not said: $out" ;; esac

# A folder that cannot be removed keeps the user whose files are in it.
installed
set_find_my true
enable
echo '^rm -rf .*/icloud-mcp-find-my$' >"$T/ctl/fail-at"
: >"$T/calls"
run uninstall.sh --user testowner --purge
[ "$status" = 1 ] && [ -d "$data" ] && [ -d "$T/ds/Users/_icloudmcp" ] && [ -d "$T/ds/Groups/_icloudmcp" ] ||
	fail "purge, folder stays: the user went: $status $out"
# A user of that name that is not the installer's is left.
for spoiled in "UserShell /bin/zsh" "NFSHomeDirectory /Users/someone"; do
	fresh
	make_ds_user "$spoiled"
	run uninstall.sh --user testowner --purge
	[ "$status" = 1 ] && [ -d "$T/ds/Users/_icloudmcp" ] || fail "purge, foreign user ($spoiled): removed: $status $out"
	called '^dscl \. -delete ' && fail "purge, foreign user ($spoiled): deleted something"
done

# --- the sign-in app: its archive is kept, and the app comes to this Mac only when asked.
kept() { echo "$config_dir/find-my-sign-in.tar.gz"; }
here_app() { echo "$mac/Applications/$sign_in_name"; }
build_here() { sed -n 's/^# build //p' "$(here_app)/Contents/MacOS/find-my-sign-in" 2>/dev/null; }
enable_here() {
	out="$(T="$T" ICLOUD_MCP_TEST_PREFIX="$mac" PATH="$stubs:$PATH" "${1:-$config_dir/install.sh}" --find-my --user testowner --sign-in-here 2>&1)"
	status=$?
}
never_started() { # test name
	called '^(sign-in-app|open)( |$)' && fail "$1: something under /Applications was started"
}
installed
cmp -s "$(kept)" "$tmp/fx/good/icloud-mcp-1.2.3-darwin-arm64/find-my-sign-in.tar.gz" || fail "first install: the archive is not kept"
[ "$(stat -f %Lp "$(kept)")" = 644 ] || fail "first install: the archive is not mode 0644"
[ ! -e "$(here_app)" ] || fail "first install: the app was put on this Mac"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] && [ ! -e "$(here_app)" ] || fail "update, no app here: one was put there: $status $out"
set_find_my true
: >"$T/calls"
enable
[ "$status" = 0 ] && [ ! -e "$(here_app)" ] || fail "--find-my without the option: put the app there: $status $out"
case "$out" in *"$sign_in_name"*) fail "--find-my without the option: speaks of the app: $out" ;; esac
grep -c '^sudo ' "$T/calls" >"$T/sudo.without"
: >"$T/calls"
# Root's tar keeps the archive's modes; this user's keeps them only with an open umask.
was="$(umask)"
umask 002
enable_here
umask "$was"
[ "$status" = 0 ] && [ "$(build_here)" = A ] || fail "--sign-in-here: no app: $status $out"
[ "$(stat -f %Lp "$(here_app)/Contents")" = 755 ] && [ "$(stat -f %Lp "$(here_app)/Contents/MacOS/find-my-sign-in")" = 755 ] ||
	fail "--sign-in-here: the app is left open to the group's writing"
called "^chown -R root:wheel .*/sign-in/$sign_in_name\$" || fail "--sign-in-here: the app is not made root's before the move"
grep -E '^(ditto|chown|chmod) ' "$T/calls" | grep -qF "$mac/Applications" && fail "--sign-in-here: changed something under /Applications before the move"
[ "$(grep -c '^sudo ' "$T/calls")" = "$(cat "$T/sudo.without")" ] || fail "--sign-in-here: runs something more as the user"
never_started "--sign-in-here"
[ -z "$(ls -A "$T/home/Library/Application Support" 2>/dev/null)" ] || fail "--sign-in-here: wrote in the home folder"
# An update renews the app that is there, without the option.
: >"$T/calls"
echo "$tmp/fx/next.tar.gz" >"$T/ctl/release"
run install.sh "${install_args[@]/$sha/$next_sha}"
[ "$status" = 0 ] && [ "$(build_here)" = B ] || fail "update: the app here is not renewed: $status $out"
never_started "update with the app here"
# A new app that cannot take the old one's place leaves the old one.
echo '^mv -h .*/sign-in/Find My Sign-In\.app ' >"$T/ctl/fail-at"
echo "$tmp/fx/good.tar.gz" >"$T/ctl/release"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] && [ "$(build_here)" = B ] || fail "renewal fails at the move: exit $status, or the old app is gone: $out"
case "$out" in *"could not be renewed"*--sign-in-here*) ;; *) fail "renewal fails: not said what to do: $out" ;; esac

# --- the option is only for the Find My step, and only with Find My on.
for args in "${install_args[*]}" "--rotate-audit --user testowner" "--make-identity"; do
	fresh
	# shellcheck disable=SC2086 # the words are the arguments
	run install.sh $args --sign-in-here
	[ "$status" = 2 ] || fail "--sign-in-here with $args: exit $status, not 2: $out"
done
for before in never once; do
	installed
	if [ "$before" = once ]; then
		set_find_my true
		enable
		set_find_my false
	fi
	: >"$T/calls"
	enable_here
	[ "$status" = 1 ] && [ ! -e "$(here_app)" ] || fail "--sign-in-here, Find My off ($before on): exit $status: $out"
	case "$out" in *"Find My is off"*) ;; *) fail "--sign-in-here, Find My off: not said: $out" ;; esac
	called '^(launchctl (bootout|kickstart|bootstrap)|install|chown|chflags) ' && fail "--sign-in-here, Find My off: changed something"
done

# --- an app that a person put there, or a link, is never replaced.
for theirs in app link; do
	installed
	set_find_my true
	if [ "$theirs" = app ]; then
		mkdir -p "$(here_app)/Contents"
		echo mine >"$(here_app)/Contents/marker"
		here_app >"$T/ctl/real-owner"
	else
		mkdir -p "$T/target"
		echo mine >"$T/target/marker"
		ln -s "$T/target" "$(here_app)"
	fi
	run install.sh "${install_args[@]}"
	[ "$status" = 0 ] || fail "update beside a person's $theirs: exit $status: $out"
	: >"$T/calls"
	enable_here
	[ "$status" = 1 ] || fail "--sign-in-here over a person's $theirs: exit $status, not 1: $out"
	case "$out" in *Trash*) ;; *) fail "--sign-in-here over a person's $theirs: not said: $out" ;; esac
	called '^(launchctl (bootout|kickstart|bootstrap)|install|chown|chflags) ' && fail "--sign-in-here over a person's $theirs: changed something"
	if [ "$theirs" = app ]; then
		[ "$(cat "$(here_app)/Contents/marker")" = mine ] && [ "$(ls "$(here_app)/Contents")" = marker ] || fail "a person's app was changed"
	else
		[ -L "$(here_app)" ] && [ "$(ls "$T/target")" = marker ] || fail "a link at the app's place was followed or replaced"
	fi
done

# --- an archive that anyone but root could have changed, or that holds more than the app, is not used.
spoil_archive_owner() { kept >"$T/ctl/real-owner"; }
spoil_archive_mode() { chmod 0664 "$(kept)"; }
spoil_archive_link() { mv "$(kept)" "$T/elsewhere.tar.gz" && ln -s "$T/elsewhere.tar.gz" "$(kept)"; }
# The installed copy refuses such a folder before it starts, so the checkout's script is run.
spoil_archive_folder() { chmod 0775 "$config_dir"; }
spoil_archive_second() {
	mkdir -p "$tmp/fx/archive-C"
	: >"$tmp/fx/archive-C/extra"
	make_archive "$(kept)" C extra
}
spoil_archive_app_link() {
	mkdir -p "$tmp/fx/archive-L"
	ln -sfn "$T/target" "$tmp/fx/archive-L/$sign_in_name"
	tar -czf "$(kept)" -C "$tmp/fx/archive-L" "$sign_in_name"
}
for spoil in owner mode link folder second app_link; do
	installed
	set_find_my true
	mkdir -p "$T/target"
	"spoil_archive_$spoil"
	if [ "$spoil" = folder ]; then
		enable_here "$deploy/install.sh"
	else
		enable_here
	fi
	[ "$status" = 0 ] || fail "archive spoilt by $spoil: exit $status, not 0: $out"
	[ ! -e "$(here_app)" ] && [ ! -L "$(here_app)" ] || fail "archive spoilt by $spoil: used"
	case "$out" in *"could not be put on this Mac"*"Find My is set up"*) ;; *) fail "archive spoilt by $spoil: not said, or Find My not set up: $out" ;; esac
	[ -e "$T/keeper-loaded" ] || fail "archive spoilt by $spoil: the keeper is not running"
done

# --- an archive that cannot be kept leaves no older one behind, and the install done.
installed
echo '^install -m 0644 .*/find-my-sign-in\.tar\.gz$' >"$T/ctl/fail-at"
run install.sh "${install_args[@]}"
[ "$status" = 0 ] && [ ! -e "$(kept)" ] || fail "archive cannot be kept: exit $status, or an old one stays: $out"
case "$out" in *"could not be kept"*) ;; *) fail "archive cannot be kept: not said: $out" ;; esac

# --- a release without the archive, or with a link for it, is refused; so is a link where it is kept.
for bad in "no-archive $no_archive_sha" "link-archive $link_archive_sha"; do
	fresh
	echo "$tmp/fx/${bad% *}.tar.gz" >"$T/ctl/release"
	run install.sh "${install_args[@]/$sha/${bad#* }}"
	expect_refused "release ${bad% *}"
	case "$out" in *"missing the Find My sign-in app"*) ;; *) fail "release ${bad% *}: no plain message: $out" ;; esac
	expect_untouched "release ${bad% *}"
done
fresh
mkdir -p "$config_dir"
echo keep >"$T/target"
ln -s "$T/target" "$(kept)"
run install.sh "${install_args[@]}"
expect_refused "link where the archive is kept"
[ ! -e "$app" ] && [ "$(cat "$T/target")" = keep ] || fail "link where the archive is kept: something was written"

# --- uninstall takes the kept archive and the app the installer put there, and no other.
for theirs in no yes link; do
	installed
	set_find_my true
	enable_here
	case "$theirs" in
	yes) here_app >"$T/ctl/real-owner" ;;
	link) mv "$(here_app)" "$T/target" && ln -s "$T/target" "$(here_app)" ;;
	esac
	run uninstall.sh --user testowner
	[ "$status" = 0 ] && [ ! -e "$(kept)" ] || fail "uninstall ($theirs): exit $status, or the archive is left: $out"
	case "$theirs" in
	no) [ ! -e "$(here_app)" ] || fail "uninstall: the app is left" ;;
	yes) [ -d "$(here_app)" ] || fail "uninstall: took a person's app" ;;
	link) [ -L "$(here_app)" ] && [ -d "$T/target/Contents" ] || fail "uninstall: followed or took a link" ;;
	esac
done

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
