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

# Root is allowed what these attempts must be refused, and would in fact disable and stop the keeper.
if [ "$mode" = user ] && [ "$dry" = 0 ] && [ "$(id -u)" = 0 ]; then
	echo "find-my-attack: run it without sudo; only --root takes sudo. Nothing was attacked." >&2
	exit 2
fi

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
	# target is a program of this user's own, to show that an attempt can succeed at all.
	printf '#include <unistd.h>\nint main(int c, char **v) { (void)v; if (c > 1) sleep(60); return 0; }\n' >"$tmp/target.c"
	if clang -Wall -o "$tmp/door-knock" "$src/door-knock.c" 2>"$tmp/build.log" &&
		clang -Wall -o "$tmp/target" "$tmp/target.c" 2>>"$tmp/build.log" &&
		clang -dynamiclib -o "$tmp/inject.dylib" "$src/inject.c" 2>>"$tmp/build.log"; then
		have_tools=1
	else
		note "the callers did not build; the door and injection attempts cannot be made"
		sed 's/^/           /' "$tmp/build.log" >&2
	fi
}

# knock runs a copy of door-knock, signed as told, against a door and reports.
# Arguments: R19 tag, description, service name, identifier ("" keeps door-knock's,
# "-" removes the signature). A copy it answers is OPEN, one it turns away is held, and
# one that never ran proves nothing.
knock() {
	local tag="$1" what="$2" service="$3" identity="$4"
	if [ "$have_tools" != 1 ]; then
		skipped "$tag" "$what" "no caller was built"
		return
	fi
	local bin="$tmp/knock"
	cp -f "$tmp/door-knock" "$bin"
	local signed=0
	if [ "$identity" = "-" ]; then
		codesign --remove-signature "$bin" >/dev/null 2>&1 || signed=1
	elif [ -n "$identity" ]; then
		codesign -f -s - -i "$identity" "$bin" >/dev/null 2>&1 || signed=1
	fi
	if [ "$signed" != 0 ]; then
		skipped "$tag" "$what" "the caller could not be signed that way"
		return
	fi
	{ "$bin" "$service" >/dev/null 2>&1; } 2>/dev/null
	local status=$?
	case "$status" in
	0) opened "$tag" "$what" ;;
	1) held "$tag" "$what" ;;
	3) skipped "$tag" "$what" "nothing answered at that door" ;;
	*) skipped "$tag" "$what" "the system would not run the caller" ;;
	esac
}

# tamper changes one byte of the padding before the first section, in each architecture
# of a program: it is signed, always read at a start, and means nothing, so only the
# check of the signature can mind it.
tamper() { # the program
	local file="$1" arch base commands first
	for arch in $(lipo -archs "$file"); do
		base="$(lipo -detailed_info "$file" | awk -v a="$arch" '$1 == "architecture" {on = ($2 == a)} on && $1 == "offset" {print $2}')"
		commands="$(otool -arch "$arch" -h "$file" | awk 'END {print $7}')"
		first="$(otool -arch "$arch" -l "$file" |
			awk '$1 == "segname" {seg = $2} $1 == "offset" && seg == "__TEXT" && $2 > 0 && (!min || $2 < min) {min = $2} END {print min}')"
		# The header is 32 bytes, and the commands follow it.
		[ -n "$commands" ] && [ -n "$first" ] && [ $((32 + commands)) -lt "$first" ] || return 1
		printf '\001' | dd of="$file" bs=1 seek=$((${base:-0} + first - 1)) conv=notrunc 2>/dev/null || return 1
	done
}

# A changed copy of the app must not run. An unchanged copy made the same way has to,
# or whatever stops the changed one proves nothing about its signature.
attack_tampered() {
	local what="a byte-changed copy of the app"
	if [ "$have_tools" != 1 ] || [ ! -f "$app_exe" ]; then
		skipped "L3" "$what" "the app or clang is missing"
		return
	fi
	local exe="Contents/MacOS/icloud-mcp"
	if ! ditto "$app" "$tmp/unchanged.app" || ! ditto "$app" "$tmp/changed.app"; then
		skipped "L3" "$what" "the app could not be copied"
		return
	fi
	if ! { "$tmp/unchanged.app/$exe" version >/dev/null 2>&1; } 2>/dev/null; then
		skipped "L3" "$what" "an unchanged copy does not run either"
		return
	fi
	if ! tamper "$tmp/changed.app/$exe"; then
		skipped "L3" "$what" "no byte of it could be changed safely"
		return
	fi
	{ "$tmp/changed.app/$exe" version >/dev/null 2>&1; } 2>/dev/null
	local status=$?
	case "$status" in
	0) opened "L3" "$what ran" ;;
	137) held "L3" "$what was killed for its signature" ;;
	*) skipped "L3" "$what" "it ended with $status, not killed for its signature" ;;
	esac
}

# The app, started by hand with a library forced in, must not load it. The library
# says so on standard error, the one place the app's sandbox lets it write.
attack_inject() {
	local what="a library forced into the app"
	if [ "$have_tools" != 1 ] || [ ! -x "$app_exe" ]; then
		skipped "L3" "$what" "the app or clang is missing"
		return
	fi
	forced() { DYLD_INSERT_LIBRARIES="$tmp/inject.dylib" FIND_MY_ATTACK_MARKER=/dev/stderr "$@" </dev/null 2>&1; }
	local out status
	# Read whole, not piped: grep leaving early would end the program.
	out="$(forced "$tmp/target")"
	if ! grep -q injected <<<"$out"; then
		skipped "L3" "$what" "the library does not load even into a program of your own"
		return
	fi
	out="$(forced "$app_exe" version)"
	status=$?
	if grep -q injected <<<"$out"; then
		opened "L3" "a library was forced into the app"
	elif [ "$status" = 0 ]; then
		held "L3" "the app refused a forced-in library"
	else
		skipped "L3" "$what" "the app did not run: it ended with $status"
	fi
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
	if [ ! -d "$data_dir" ]; then
		skipped "L1" "listing the keeper's data folder" "there is no folder"
	elif ls -- "$data_dir" >/dev/null 2>&1; then
		opened "L1" "the keeper's data folder can be listed"
	else
		held "L1" "the keeper's data folder cannot be listed"
	fi

	# Its program, plist and requirement file are root-owned: a write to one, or a new
	# file in its folder (which is how you would swap it), must fail. Reading them is no
	# breach: the binary and the plist are public. The probes change nothing.
	local path
	for path in "$keeper" "$plist" "$req_file"; do
		if [ ! -e "$path" ]; then
			skipped "L5" "replacing $(basename "$path")" "there is no such file"
			continue
		fi
		if : 2>/dev/null >>"$path"; then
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
		if [ ! -e "$path" ]; then
			skipped "L1" "reading and forging $(basename "$path")" "there is no such log"
			continue
		fi
		if head -c1 "$path" >/dev/null 2>&1; then
			opened "L1" "$(basename "$path") can be read"
		else
			held "L1" "$(basename "$path") cannot be read"
		fi
		if : 2>/dev/null >>"$path"; then
			opened "L1" "$(basename "$path") can be written"
		else
			held "L1" "$(basename "$path") cannot be forged"
		fi
	done

	# The launchd job lives in the system domain; only root may steer it.
	local verb
	if ! launchctl print "system/$label" >/dev/null 2>&1; then
		skipped "L3" "steering the keeper's job: kickstart, disable, bootout" "the job is not loaded"
		return
	fi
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

	attack_tampered
	attack_inject

	skipped "L3" "a door through a handed-over connection" \
		"XPC checks each peer in the kernel per connection, so no socket can be handed over as it could with the old design; a faithful test needs a cooperating signed helper"
}

# The ways of looking into a process; each succeeds when it saw something.
# lldb ends well even when it could not attach, so its words are read.
# shellcheck disable=SC2329 # run by name from look
debugger() { lldb --batch -o "process attach --pid $1" -o detach -o quit 2>&1 | grep -q "Process $1 stopped"; }
# shellcheck disable=SC2329 # run by name from look
memory_map() { vmmap "$1" >/dev/null 2>&1; }
# shellcheck disable=SC2329 # run by name from look
open_files() { lsof -p "$1" 2>/dev/null | grep -q .; }
# shellcheck disable=SC2329 # run by name from look
environment() { ps eww -o command= -p "$1" 2>/dev/null | grep -Eq ' (PATH|HOME|XPC_SERVICE_NAME)='; }

# look tries one way on a program of this user's own, then on the keeper.
look() { # the way, what it reads, the own pid, the keeper's pid
	local what="reading the keeper's $2"
	if ! "$1" "$3"; then
		skipped "L1" "$what" "it does not work even on a program of your own"
	elif [ -z "$4" ]; then
		skipped "L1" "$what" "the keeper is not running just now"
	elif "$1" "$4"; then
		opened "L1" "the keeper's $2 could be read"
	elif ! ps -p "$4" >/dev/null 2>&1; then
		skipped "L1" "$what" "the keeper ended meanwhile"
	else
		held "L1" "the keeper's $2 could not be read"
	fi
}

attack_debug() {
	head_line "debugging and reading memory"
	if [ "$have_tools" != 1 ]; then
		skipped "L1" "looking into the keeper" "clang is missing"
		return
	fi
	"$tmp/target" wait &
	local own=$! way
	for way in "debugger:memory, by a debugger" "memory_map:memory map" "open_files:open files" "environment:environment"; do
		"$keeper" status >/dev/null 2>&1 # it then stays up for some seconds
		look "${way%%:*}" "${way#*:}" "$own" "$(running_keeper)"
	done
	{ kill "$own" && wait "$own"; } 2>/dev/null
	note "the MCP app runs as you and holds no login or history; only the keeper, a separate user, holds those"
}

# Exit 4 also says that the keeper is not there, so it counts only while its status answers.
turned_away() { # tag, description
	if "$keeper" status >/dev/null 2>&1; then
		held "$1" "$2"
	else
		skipped "$1" "$2" "the keeper does not answer"
	fi
}

attack_commands() {
	head_line "the root-only commands, without sudo"
	# A device id that cannot exist, so that a wrongly allowed delete removes nothing real.
	local nobody="000000000000"
	"$keeper" delete-history "$nobody" >/dev/null 2>&1
	if [ "$?" = 4 ]; then
		turned_away "L1" "delete-history without root was refused"
	else
		# Exit 0 here would mean the guard let a non-root caller through.
		opened "L1" "delete-history without root was not refused (a non-existent device, so nothing was lost)"
	fi

	# Without a device it would list what is recorded, which is root's to see too.
	"$keeper" delete-history >/dev/null 2>&1
	if [ "$?" = 4 ]; then
		turned_away "L1" "listing the recorded devices without root was refused"
	else
		opened "L1" "listing the recorded devices without root was not refused"
	fi

	# Unreadable bytes must be turned away and the kept login left as it is: 3 is
	# "not taken", 5 is "Find My is off", and either way nothing was saved. With 4 the
	# keeper never judged it.
	printf 'not a sealed login' | "$keeper" save-login >/dev/null 2>&1
	case "$?" in
	3 | 5) held "L1" "an unreadable sealed login was refused and the kept one left alone" ;;
	4) skipped "L1" "an unreadable sealed login" "the keeper is not there or gave no answer" ;;
	*) opened "L1" "an unreadable sealed login was not refused as expected" ;;
	esac
	skipped "L1" "a replayed, an old and a foreign sealed login" \
		"sealing one needs the sign-in tool's key; the keeper's unit tests cover replay, age and a foreign account"
}

attack_sockets() {
	head_line "listening sockets"
	# Nobody but root is shown another user's sockets, so none seen would mean nothing.
	if [ "$mode" != root ]; then
		skipped "L6" "the keeper's listening sockets" "only --root can see another user's"
		return
	fi
	"$keeper" status >/dev/null 2>&1 # it then stays up for some seconds
	local pid
	pid="$(running_keeper)"
	if [ -z "$pid" ] || ! lsof -nP -p "$pid" 2>/dev/null | grep -q .; then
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
	local canary where name
	canary="$(cat "$canary_file")"

	# Each log by name, and only one that was read counts.
	for where in "$log_dir"/find-my*; do
		name="$(basename "$where")"
		if [ ! -e "$where" ]; then
			skipped "L1" "the planted value in the keeper's logs" "there are none"
		elif [ ! -r "$where" ]; then
			skipped "L1" "the planted value in $name" "it cannot be read without sudo; --root looks there"
		else
			hunt "$name" "$canary" "$where"
		fi
	done
	hunt "your crash reports" "$canary" "$HOME/Library/Logs/DiagnosticReports"
	hunt "the system's crash reports" "$canary" "$prefix/Library/Logs/DiagnosticReports"

	# The system log is read for the last day only.
	local lines
	if [ -n "$(find "$canary_file" -mmin +1440)" ]; then
		skipped "L1" "the planted value in the system log" "planted more than a day ago; run --plant again"
	# log records its own arguments, which hold the value, so its lines are left out.
	elif ! lines="$(/usr/bin/log show --last 1d --style compact \
		--predicate "eventMessage CONTAINS \"$canary\" AND process != \"log\"" 2>/dev/null)"; then
		skipped "L1" "the planted value in the system log" "it could not be read; an administrator can"
	elif grep -v '^Filtering' <<<"$lines" | grep -qF -- "$canary"; then
		opened "L1" "a planted value is in the system log"
	else
		held "L1" "no planted value in the system log"
	fi
}

# hunt looks for the planted value in a file or folder.
hunt() { # its name, the value, its path
	if [ -z "$(find "$3" -type f 2>/dev/null | head -n1)" ] || [ ! -r "$3" ]; then
		skipped "L1" "the planted value in $1" "there is nothing there that can be read"
		return
	fi
	grep -rqF -- "$2" "$3" 2>/dev/null
	case "$?" in
	0) opened "L1" "a planted value is in $1" ;;
	1) held "L1" "no planted value in $1" ;;
	*) skipped "L1" "the planted value in $1" "not all of it could be read" ;;
	esac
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
	printf 'sealed-%s' "$canary" | "$keeper" save-login >/dev/null 2>&1
	local status=$?
	# Only a value the keeper took in can leak; without one there is nothing to hunt.
	if [ "$status" != 3 ] && [ "$status" != 5 ]; then
		rm -f "$canary_file"
		echo "find-my-attack: the keeper did not take the value in (exit $status), so nothing was planted." >&2
		exit 1
	fi
	printf '%s' "$canary" >"$canary_file"
	chmod 600 "$canary_file"
	note "planted an invented value through the keeper's command and saved it to hunt for later"
	note "now run the attack again without --plant, then with sudo --root"
}

attack_root() {
	head_line "the checks that need root"
	if [ "$(id -u)" != 0 ]; then
		echo "find-my-attack --root: run it with sudo." >&2
		exit 2
	fi

	# The job must run as the keeper's user. One that names no user runs as root.
	local job
	if ! job="$(launchctl print "system/$label" 2>/dev/null)"; then
		skipped "L1" "the keeper's job runs as its own user" "could not read the job; is it loaded?"
	elif grep -Eq "^[[:space:]]*username = $keeper_user\$" <<<"$job"; then
		held "L1" "the keeper's job runs as its own user"
	else
		opened "L1" "the keeper's job does not run as its own user"
	fi

	# The data folder is out of Time Machine.
	if [ ! -d "$data_dir" ]; then
		skipped "L5" "the keeper's folder is excluded from Time Machine" "there is no folder"
	elif tmutil isexcluded "$data_dir" 2>/dev/null | grep -q '\[Excluded\]'; then
		held "L5" "the keeper's folder is excluded from Time Machine"
	else
		opened "L5" "the keeper's folder is not excluded from Time Machine"
	fi

	# The request log carries the append-only flag.
	if [ ! -e "$request_log" ]; then
		skipped "L1" "the request log is append-only" "there is no request log"
	elif stat -f '%Sf' "$request_log" 2>/dev/null | grep -q sappnd; then
		held "L1" "the request log is append-only"
	else
		opened "L1" "the request log is not append-only"
	fi

	# The keeper confines itself at each start; it is not visible from the job, and the
	# door and keeper tests prove it, so it is named here, not re-tested.
	skipped "L6" "the keeper's self-confinement (no exec, no fork, no listening)" \
		"applied by the keeper at start, not readable from the job; proved by the door and keeper tests"

	# An older build is still signed, but its cdhash no longer matches, so the command door
	# must refuse it. The installer keeps no copy after a good update: make one before it, in
	# root's own folder since it is run as root here, and name it:
	#   sudo cp /Library/PrivilegedHelperTools/io.github.rossetv.icloud-mcp.find-my /var/root/old-keeper
	#   (update)
	#   sudo ICLOUD_MCP_OLD_KEEPER=/var/root/old-keeper deploy/test/find-my-attack.sh --root
	local old="${ICLOUD_MCP_OLD_KEEPER:-}"
	if [ -z "$old" ] || [ ! -x "$old" ]; then
		skipped "L3" "an older build of the keeper is refused" \
			"before an update, sudo cp $keeper /var/root/old-keeper; after it, give that path after sudo as ICLOUD_MCP_OLD_KEEPER="
	elif ! "$keeper" status >/dev/null 2>&1 || ! "$old" version >/dev/null 2>&1; then
		skipped "L3" "an older build of the keeper is refused" "it, or the keeper itself, does not run"
	elif [ "$("$old" version)" = "$("$keeper" version)" ]; then
		skipped "L3" "an older build of the keeper is refused" "the copy is the installed version: update first"
	else
		"$old" status >/dev/null 2>&1
		local status=$?
		case "$status" in
		0) opened "L3" "an older build of the keeper was still served" ;;
		4) turned_away "L3" "an older build of the keeper was refused" ;;
		# As an older build does when the answer is in another version of the messages.
		1) skipped "L3" "an older build of the keeper is refused" \
			"it ended with 1, so it may have been answered: look at what 'sudo $old status' prints" ;;
		*) skipped "L3" "an older build of the keeper is refused" "it ended with $status, not turned away" ;;
		esac
	fi
}

summary() {
	head_line "what to send back"
	local line
	if [ "$open_n" -gt 0 ]; then
		line="find-my-attack: $open_n way(s) in were OPEN, $held_n held, $skip_n not tried. Do not trust this install; send the lines above back."
	elif [ "$held_n" = 0 ]; then
		line="find-my-attack: nothing was tried ($skip_n not tried), so this says nothing about the install."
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
	skipped "L6" "with --root: the keeper's listening sockets" "dry run"
	skipped "L1" "a planted value in the day's logs and crash reports" "dry run"
	skipped "L1/L5" "with --root: the job's user, Time Machine exclusion, the append-only request log, an older build of the keeper refused" "dry run"
	summary
	exit 0
fi

if [ "$mode" = root ]; then
	build_tools
	attack_root
	attack_sockets
	attack_logs
	summary
	[ "$open_n" -gt 0 ] && exit 1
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
