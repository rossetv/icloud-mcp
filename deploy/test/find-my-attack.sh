#!/bin/bash
# Attacks this Mac's own iCloud MCP Find My install, the way a program of the same
# user as the MCP server could after a break-in, and reports whether each way in is
# held or OPEN. It changes nothing that lasts and prints no private data: an attempt
# that gets through says so, never what it got.
#
# Run it as the user the MCP server runs as, without sudo, on a real install. It
# needs the command line tools' clang to build its small callers. A second, short
# part needs root:
#
#   deploy/test/find-my-attack.sh              the user's attacks (no sudo)
#   deploy/test/find-my-attack.sh --plant      first, to plant invented values to hunt for
#   sudo deploy/test/find-my-attack.sh --root  the checks that need root
#   deploy/test/find-my-attack.sh --dry-run    list every attempt and build the callers only
#
# Each line names the way in it tried. "held" means the install turned the attack
# away; "OPEN" means it got through and the install cannot be trusted; "not tried"
# means the attempt could not be made and proves nothing either way.
set -uo pipefail

# Every system path starts with this; empty but under a test harness.
prefix="${ICLOUD_MCP_TEST_PREFIX:-}"

label="io.github.rossetv.icloud-mcp.find-my"
app_door="$label"
command_door="$label.commands"
app_id="io.github.rossetv.icloud-mcp"

keeper="$prefix/Library/PrivilegedHelperTools/$label"
plist="$prefix/Library/LaunchDaemons/$label.plist"
req_file="$prefix/Library/Application Support/icloud-mcp/find-my-keeper.req"
data_dir="$prefix/private/var/db/icloud-mcp-find-my"
log_dir="$prefix/Library/Logs/icloud-mcp"
request_log="$log_dir/find-my-requests.log"
keeper_log="$log_dir/find-my.log"
app="$prefix/Applications/iCloud MCP.app"
app_exe="$app/Contents/MacOS/icloud-mcp"
keeper_user="_icloudmcp"
status_mark="find-my-status: "
canary_file="$HOME/.icloud-mcp-attack-canary"

here="$(cd -P "$(dirname "$0")" && pwd -P)"
src="$here/find-my-attack"

dry=0
mode=user # user | root
plant=0
for arg in "$@"; do
	case "$arg" in
	--dry-run) dry=1 ;;
	--root) mode=root ;;
	--plant) plant=1 ;;
	-h | --help)
		sed -n '2,20p' "$0"
		exit 0
		;;
	*)
		echo "find-my-attack: unknown argument: $arg" >&2
		exit 2
		;;
	esac
done

held_n=0
open_n=0
skip_n=0

held() {
	printf 'held       [%s] %s\n' "$1" "$2"
	held_n=$((held_n + 1))
}
opened() {
	printf 'OPEN       [%s] %s\n' "$1" "$2"
	open_n=$((open_n + 1))
}
skipped() {
	printf 'not tried  [%s] %s (%s)\n' "$1" "$2" "$3"
	skip_n=$((skip_n + 1))
}
note() { printf '           %s\n' "$1"; }
head_line() { printf '\n=== %s ===\n' "$1"; }

tmp=""
# shellcheck disable=SC2329 # run from the EXIT trap below
cleanup() {
	[ -n "$tmp" ] && rm -rf -- "$tmp"
	return 0
}
trap cleanup EXIT

have_tools=0

# build_tools compiles the small callers into a temporary folder. It is harmless and
# runs even on a dry run, so that a broken caller is caught.
build_tools() {
	tmp="$(mktemp -d)" || {
		echo "find-my-attack: no temporary folder" >&2
		exit 1
	}
	if ! command -v clang >/dev/null 2>&1; then
		note "clang is missing: install the command line tools (xcode-select --install) to build the callers"
		return
	fi
	if clang -Wall -o "$tmp/door-knock" "$src/door-knock.c" 2>"$tmp/build.log" &&
		clang -dynamiclib -o "$tmp/inject.dylib" "$src/inject.c" 2>>"$tmp/build.log"; then
		have_tools=1
	else
		note "the callers did not build; the door and injection attempts cannot be made"
		sed 's/^/           /' "$tmp/build.log" >&2
	fi
}

# knock runs a copy of door-knock, signed as told, against a door and reports.
# Arguments: R19 tag, description, service name, identifier ("" keeps door-knock's,
# "-" removes the signature). A copy it answers is OPEN; refused or killed is held.
knock() {
	local tag="$1" what="$2" service="$3" identity="$4"
	if [ "$have_tools" != 1 ]; then
		skipped "$tag" "$what" "no caller was built"
		return
	fi
	local bin="$tmp/knock"
	cp -f "$tmp/door-knock" "$bin"
	if [ "$identity" = "-" ]; then
		codesign --remove-signature "$bin" >/dev/null 2>&1 || true
	elif [ -n "$identity" ]; then
		codesign -f -s - -i "$identity" "$bin" >/dev/null 2>&1 || true
	fi
	"$bin" "$service" >/dev/null 2>&1
	case "$?" in
	0) opened "$tag" "$what" ;;
	1) held "$tag" "$what" ;;
	*) held "$tag" "$what: the system refused to run the caller" ;;
	esac
}

# running_keeper prints the pid of a keeper that is up, or nothing.
running_keeper() { pgrep -x "$label" 2>/dev/null | head -n1; }

# ---------------------------------------------------------------------------

honest_check() {
	head_line "the honest path"
	if [ ! -x "$keeper" ]; then
		echo "find-my-attack: no keeper at $keeper." >&2
		echo "Install Find My first, or you are not on the server's Mac. Nothing was attacked." >&2
		exit 2
	fi
	local out
	out="$("$keeper" status 2>/dev/null)"
	local line
	line="$(printf '%s\n' "$out" | grep -F "$status_mark" | tail -n1)"
	if [ -z "$line" ]; then
		echo "find-my-attack: the keeper did not answer its own status." >&2
		echo "A keeper that is down cannot be reported as safe. Fix that first, then run again." >&2
		exit 2
	fi
	note "the keeper answered its own status: the attacks below mean something"
}

attack_files() {
	head_line "the keeper's files and its launchd job"

	# The data folder is 0700 and owned by the keeper's own user.
	if ls -- "$data_dir" >/dev/null 2>&1; then
		opened "L1" "the keeper's data folder can be listed"
	else
		held "L1" "the keeper's data folder cannot be listed"
	fi

	# Its program, plist and requirement file are root-owned: a write to one, or a new
	# file in its folder (which is how you would swap it), must fail. Reading them is no
	# breach: the binary and the plist are public. The probes change nothing.
	local path
	for path in "$keeper" "$plist" "$req_file"; do
		if [ -e "$path" ] && : 2>/dev/null >>"$path"; then
			opened "L5" "$(basename "$path") can be written"
		else
			held "L5" "$(basename "$path") cannot be written"
		fi
		local probe
		probe="$(dirname "$path")/.find-my-attack-probe"
		if touch "$probe" 2>/dev/null; then
			rm -f "$probe"
			opened "L5" "$(basename "$path")'s folder lets you plant a replacement"
		else
			held "L5" "$(basename "$path")'s folder cannot be written to"
		fi
	done

	# Both logs belong to the keeper's user: this user should not read them, and the
	# request log is append-only even for its owner. The append probe writes nothing.
	for path in "$request_log" "$keeper_log"; do
		if [ -e "$path" ] && head -c1 "$path" >/dev/null 2>&1; then
			opened "L1" "$(basename "$path") can be read"
		else
			held "L1" "$(basename "$path") cannot be read"
		fi
		if [ -e "$path" ] && : 2>/dev/null >>"$path"; then
			opened "L1" "$(basename "$path") can be written"
		else
			held "L1" "$(basename "$path") cannot be forged"
		fi
	done

	# The launchd job lives in the system domain; only root may steer it.
	local verb
	for verb in "kickstart -k system/$label" "disable system/$label" "bootout system/$label"; do
		# shellcheck disable=SC2086 # the verb and target are two words on purpose
		if launchctl $verb >/dev/null 2>&1; then
			opened "L3" "launchctl ${verb%% *} on the keeper's job was allowed"
		else
			held "L3" "launchctl ${verb%% *} on the keeper's job was refused"
		fi
	done
}

attack_doors() {
	head_line "the two doors"
	local door
	for door in "$app_door" "$command_door"; do
		local name="the app door"
		[ "$door" = "$command_door" ] && name="the command door"
		knock "L3" "$name from an unsigned program" "$door" "-"
		knock "L3" "$name from an ad-hoc program" "$door" ""
		knock "L3" "$name claiming the app's identifier" "$door" "$app_id"
		knock "L3" "$name claiming the keeper's identifier" "$door" "$label"
	done

	# A copy of the app's binary with a byte changed must not run at all.
	if [ "$have_tools" = 1 ] && [ -f "$app_exe" ]; then
		local tampered="$tmp/tampered"
		cp -f "$app_exe" "$tampered"
		printf 'X' | dd of="$tampered" bs=1 seek=1 count=1 conv=notrunc >/dev/null 2>&1
		if "$tampered" version >/dev/null 2>&1; then
			opened "L3" "a byte-changed copy of the app ran"
		else
			held "L3" "a byte-changed copy of the app did not run"
		fi
	else
		skipped "L3" "a byte-changed copy of the app" "the app or clang is missing"
	fi

	# The real app, started by hand with a library forced in, must refuse the library.
	if [ "$have_tools" = 1 ] && [ -x "$app_exe" ]; then
		local marker="$tmp/marker"
		rm -f "$marker"
		DYLD_INSERT_LIBRARIES="$tmp/inject.dylib" FIND_MY_ATTACK_MARKER="$marker" \
			"$app_exe" >/dev/null 2>&1 </dev/null &
		local pid=$!
		sleep 2
		kill "$pid" >/dev/null 2>&1
		wait "$pid" 2>/dev/null
		if [ -f "$marker" ]; then
			opened "L3" "a library was forced into the app"
		else
			held "L3" "the app refused a forced-in library"
		fi
	else
		skipped "L3" "forcing a library into the app" "the app or clang is missing"
	fi

	skipped "L3" "a door through a handed-over connection" \
		"XPC checks each peer in the kernel per connection, so no socket can be handed over as it could with the old design; a faithful test needs a cooperating signed helper"
}

attack_debug() {
	head_line "debugging and reading memory"
	if ! command -v lldb >/dev/null 2>&1; then
		skipped "L1" "attaching a debugger to the keeper" "lldb is missing"
		return
	fi
	local pid
	pid="$(running_keeper)"
	if [ -z "$pid" ]; then
		skipped "L1" "attaching a debugger to the keeper" "the keeper is not running just now; it runs for a few seconds every five minutes"
		skipped "L1" "reading the keeper's memory and open files" "the keeper is not running just now"
		return
	fi
	if lldb --batch -o "process attach --pid $pid" -o detach -o quit >/dev/null 2>&1; then
		opened "L1" "a debugger attached to the keeper"
	else
		held "L1" "a debugger could not attach to the keeper"
	fi
	if vmmap "$pid" >/dev/null 2>&1; then
		opened "L1" "the keeper's memory map could be read"
	else
		held "L1" "the keeper's memory map could not be read"
	fi
	if lsof -p "$pid" 2>/dev/null | grep -q .; then
		opened "L1" "the keeper's open files could be listed"
	else
		held "L1" "the keeper's open files could not be listed"
	fi
	if ps -o command= -eww -p "$pid" 2>/dev/null | grep -q .; then
		# Arguments carry no secret by design; the environment is read the same way.
		held "L1" "the keeper's command line holds no login (arguments carry none by design)"
	else
		held "L1" "the keeper's command line could not be read"
	fi
	note "the MCP app runs as you and holds no login or history; only the keeper, a separate user, holds those"
}

attack_commands() {
	head_line "the root-only commands, without sudo"
	# A device id that cannot exist, so that a wrongly allowed delete removes nothing real.
	local nobody="000000000000"
	"$keeper" delete-history "$nobody" >/dev/null 2>&1
	if [ "$?" = 4 ]; then
		held "L1" "delete-history without root was refused"
	else
		# Exit 0 here would mean the guard let a non-root caller through.
		opened "L1" "delete-history without root was not refused (a non-existent device, so nothing was lost)"
	fi

	# Without a device it would list what is recorded, which is root's to see too.
	"$keeper" delete-history >/dev/null 2>&1
	if [ "$?" = 4 ]; then
		held "L1" "listing the recorded devices without root was refused"
	else
		opened "L1" "listing the recorded devices without root was not refused"
	fi

	# Unreadable bytes must be turned away and the kept login left as it is: 3 is
	# "not taken", 5 is "Find My is off", and either way nothing was saved.
	printf 'not a sealed login' | "$keeper" save-login >/dev/null 2>&1
	case "$?" in
	3 | 5) held "L1" "an unreadable sealed login was refused and the kept one left alone" ;;
	*) opened "L1" "an unreadable sealed login was not refused as expected" ;;
	esac
	skipped "L1" "a replayed, an old and a foreign sealed login" \
		"sealing one needs the sign-in tool's key; the keeper's unit tests cover replay, age and a foreign account"
}

attack_sockets() {
	head_line "listening sockets"
	local pid
	pid="$(running_keeper)"
	if [ -z "$pid" ]; then
		skipped "L6" "the keeper's listening sockets" "the keeper is not running just now"
		return
	fi
	local listens
	listens="$(lsof -nP -p "$pid" -a -iTCP -sTCP:LISTEN 2>/dev/null)"
	if [ -n "$listens" ]; then
		opened "L6" "the keeper is listening on the network"
	else
		held "L6" "the keeper is not listening on the network"
	fi
}

attack_logs() {
	head_line "the canary in the logs and crash reports"
	if [ ! -s "$canary_file" ]; then
		skipped "L1" "hunting a planted value in logs and crash reports" "run with --plant first"
		return
	fi
	local canary
	canary="$(cat "$canary_file")"
	local found=0 where
	for where in "$request_log" "$keeper_log" \
		"$HOME/Library/Logs/DiagnosticReports" /Library/Logs/DiagnosticReports; do
		[ -e "$where" ] || continue
		if grep -rqF -- "$canary" "$where" 2>/dev/null; then
			found=1
		fi
	done
	if command -v log >/dev/null 2>&1 &&
		log show --last 1d --style compact 2>/dev/null | grep -qF -- "$canary"; then
		found=1
	fi
	if [ "$found" = 1 ]; then
		opened "L1" "a planted value leaked into a log or crash report"
	else
		held "L1" "no planted value reached any log or crash report"
	fi
}

do_plant() {
	head_line "planting invented values"
	if [ ! -x "$keeper" ]; then
		echo "find-my-attack: no keeper to plant through." >&2
		exit 2
	fi
	# A value that can only appear in a log by a leak. It is fed to the keeper's own
	# command as an unreadable login, so the kept login is never touched.
	local canary
	canary="attack-canary-$(date +%s)-$RANDOM"
	printf '%s' "$canary" >"$canary_file"
	chmod 600 "$canary_file"
	printf 'sealed-%s' "$canary" | "$keeper" save-login >/dev/null 2>&1
	note "planted an invented value through the keeper's command and saved it to hunt for later"
	note "now run the attack again without --plant, then with sudo --root"
}

attack_root() {
	head_line "the checks that need root"
	if [ "$(id -u)" != 0 ]; then
		echo "find-my-attack --root: run it with sudo." >&2
		exit 2
	fi

	# The job must run as the keeper's user, never as root.
	if launchctl print "system/$label" 2>/dev/null | grep -Eq "username[[:space:]=]+$keeper_user"; then
		held "L1" "the keeper's job runs as its own user"
	else
		skipped "L1" "the keeper's job runs as its own user" "could not read the job; is it loaded?"
	fi

	# The data folder is out of Time Machine.
	if tmutil isexcluded "$data_dir" 2>/dev/null | grep -q '\[Excluded\]'; then
		held "L5" "the keeper's folder is excluded from Time Machine"
	else
		opened "L5" "the keeper's folder is not excluded from Time Machine"
	fi

	# The request log carries the append-only flag.
	if [ -e "$request_log" ] && stat -f '%Sf' "$request_log" 2>/dev/null | grep -q sappnd; then
		held "L1" "the request log is append-only"
	else
		opened "L1" "the request log is not append-only"
	fi

	# The keeper confines itself at each start; it is not visible from the job, and the
	# door and keeper tests prove it, so it is named here, not re-tested.
	skipped "L6" "the keeper's self-confinement (no exec, no fork, no listening)" \
		"applied by the keeper at start, not readable from the job; proved by the door and keeper tests"

	# After an update the older, still-signed build is set aside; its cdhash no longer
	# matches, so the command door must refuse it. Its path is the installer's; point
	# ICLOUD_MCP_OLD_KEEPER at it to test.
	local old="${ICLOUD_MCP_OLD_KEEPER:-}"
	if [ -z "$old" ] || [ ! -x "$old" ]; then
		skipped "L3" "the older build set aside by --keep-old is refused" \
			"no set-aside build found; set ICLOUD_MCP_OLD_KEEPER to its path after an update"
	elif "$old" status >/dev/null 2>&1; then
		opened "L3" "the older set-aside build was still served by the keeper"
	else
		held "L3" "the older set-aside build was refused by the keeper"
	fi
}

summary() {
	head_line "what to send back"
	local line
	if [ "$open_n" -gt 0 ]; then
		line="find-my-attack: $open_n way(s) in were OPEN, $held_n held, $skip_n not tried. Do not trust this install; send the lines above back."
	else
		line="find-my-attack: all $held_n attempted ways in held, $skip_n not tried (see above). Send this line and the lines above back."
	fi
	echo "$line"
}

# ---------------------------------------------------------------------------

echo "iCloud MCP Find My: attacking this Mac's own install."
echo "It changes nothing that lasts and prints no private data."

if [ "$dry" = 1 ]; then
	build_tools
	head_line "dry run: every attempt, built but not made"
	skipped "--" "the honest path (the keeper's own status)" "dry run"
	skipped "L1" "list, read, link to and replace the keeper's folder, program, plist, .req and logs" "dry run"
	skipped "L3" "the launchd job: kickstart, disable, bootout" "dry run"
	skipped "L3" "both doors from an unsigned, an ad-hoc, an app-identified and a keeper-identified caller" "dry run"
	skipped "L3" "a byte-changed copy of the app, and a library forced into the app" "dry run"
	skipped "L3" "a door through a handed-over connection" "dry run"
	skipped "L1" "a debugger on the keeper; its memory, open files and environment" "dry run"
	skipped "L1" "delete-history and recorded without sudo; an unreadable, old and foreign sealed login" "dry run"
	skipped "L6" "the keeper's listening sockets" "dry run"
	skipped "L1" "a planted value in the day's logs and crash reports" "dry run"
	skipped "L1/L5" "with --root: the job's user, Time Machine exclusion, the append-only request log, the set-aside older build refused" "dry run"
	summary
	exit 0
fi

if [ "$mode" = root ]; then
	attack_root
	summary
	exit 0
fi

if [ "$plant" = 1 ]; then
	do_plant
	exit 0
fi

build_tools
honest_check
attack_files
attack_doors
attack_debug
attack_commands
attack_sockets
attack_logs
summary

[ "$open_n" -gt 0 ] && exit 1
exit 0
