#!/bin/bash
# Installs a pinned, verified release of iCloud MCP, re-signed with a local code-signing identity.
# Run it from a checkout of this repository: the release must carry the entitlements in
# packaging/icloud-mcp.entitlements for the app and in packaging/photo-helper/photo.entitlements
# for the photo helper inside it, no more and no less.
#
#   sudo deploy/install.sh --version 1.2.3 --sha256 <tarball sha256> --identity "iCloud MCP Local" \
#     --keychain /Library/Keychains/icloud-mcp-signing.keychain-db --user someone
#   (add --keychain-password-file PATH to unlock the keychain without a prompt)
#   sudo deploy/install.sh --make-identity --identity "iCloud MCP Local" \
#     --keychain /Library/Keychains/icloud-mcp-signing.keychain-db
#   sudo deploy/install.sh --rotate-audit --user someone
#   sudo "/Library/Application Support/icloud-mcp/install.sh" --find-my --user someone [--sign-in-here] [--host NAME]
set -euo pipefail

# Every system path starts with this; empty except under deploy/test.
prefix="${ICLOUD_MCP_TEST_PREFIX:-}"

app_name="iCloud MCP.app"
app_id="io.github.rossetv.icloud-mcp"
exe_name="icloud-mcp"
app="$prefix/Applications/$app_name"
# Fixed: the app's sandbox entitlements name these two folders.
config_dir="$prefix/Library/Application Support/icloud-mcp"
log_dir="$prefix/Library/Logs/icloud-mcp"
config="$config_dir/config.json"
secret="$config_dir/gateway-secret"
audit="$log_dir/audit.log"
stderr_log="$log_dir/stderr.log"
issuer="https://token.actions.githubusercontent.com"
here="$(cd -P "$(dirname "$0")" && pwd -P)"
entitlements="$(dirname "$here")/packaging/icloud-mcp.entitlements"
helper_entitlements="$(dirname "$here")/packaging/photo-helper/photo.entitlements"
# Where the photo helper sits in the app.
helper_path="Contents/XPCServices/io.github.rossetv.icloud-mcp.photo.xpc"

# Find My's keeper, a small program under a user of its own. Its names are fixed: it holds them itself.
keeper_label="io.github.rossetv.icloud-mcp.find-my"
keeper="$prefix/Library/PrivilegedHelperTools/$keeper_label"
keeper_plist="$prefix/Library/LaunchDaemons/$keeper_label.plist"
keeper_req="$config_dir/find-my-keeper.req"
keeper_user="_icloudmcp"
keeper_data="$prefix/private/var/db/icloud-mcp-find-my"
keeper_log="$log_dir/find-my.log"
keeper_requests="$log_dir/find-my-requests.log"
# The version of what the keeper and its callers say to each other: findmy.Wire.
keeper_wire=1

# The sign-in app: its archive is kept from the release, and put on this Mac only when asked.
sign_in_name="Find My Sign-In.app"
sign_in_app="$prefix/Applications/$sign_in_name"
sign_in_archive="$config_dir/find-my-sign-in.tar.gz"

usage() {
	cat >&2 <<'EOF'
usage: install.sh --version X.Y.Z --sha256 HEX --identity NAME --keychain PATH --user USER
                  [--label LABEL] [--repo OWNER/REPO] [--keychain-password-file PATH] [--host NAME]
       install.sh --make-identity --identity NAME --keychain PATH
       install.sh --rotate-audit --user USER [--label LABEL]
       install.sh --find-my --user USER [--label LABEL] [--sign-in-here] [--host NAME]

--find-my: sets Find My up, or turns it off, as find_my.on in config.json says.
--sign-in-here: you sign in to Find My on this Mac: puts the sign-in app in /Applications.
--host: the name your laptop reaches this Mac by, for the code it is given (default: NAME.local).

--keychain-password-file: a regular file owned by root, mode 0600 or stricter, in a folder only
root can write; its one line is the keychain's password. The keychain name must hold no spaces.

exit status: 0 done; 1 failed before the running app was touched; 2 wrong usage;
3 failed after the service was stopped, the old app is back and running, and so is Find My's keeper;
4 failed after the service was stopped and the old app or keeper could not be put back, or the app
did not come up after --find-my restarted it: it is down;
5 the old app or keeper did not stop in time; it was started again and nothing changed (safe to retry
later);
6 --find-my: Find My could not be set up: the app runs as before, and Find My as it did before
EOF
	final_status=2
	exit 2
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

# bootout can return while the old service is still ending; replacing the app or bootstrapping
# before it is gone fails.
wait_unloaded() {
	for _ in $(seq 1 30); do
		launchctl print "gui/$uid/$label" >/dev/null 2>&1 || return 0
		sleep 1
	done
	slow_stop=1
	die "the old service did not stop within 30 seconds: run the install again"
}

pid_of() { # launchctl print output; the pid, or nothing
	printf '%s\n' "$1" | awk '$1 == "pid" && $2 == "=" {print $3; exit}'
}

# The owner's files are read and written as the owner, and only when they are plain files: a link
# to /dev/zero or a FIFO there would fill the disk or hang the install while it holds the lock.
# owner_read: the file's bytes, at most 1 MiB; fails on anything else.
owner_read() { # path
	# shellcheck disable=SC2016 # the inner shell expands its arguments
	sudo -u "#$uid" /bin/sh -c '[ -f "$1" ] && [ ! -L "$1" ] && /usr/bin/head -c 1048577 "$1"' sh "$1"
}
# owner_write: the file's content comes on stdin; refuses a target that is not a plain file.
owner_write() { # folder, path
	# shellcheck disable=SC2016 # the inner shell expands its arguments
	sudo -u "#$uid" /bin/sh -c 'umask 022 && /bin/mkdir -p "$1" &&
		{ { [ ! -e "$2" ] && [ ! -L "$2" ]; } || { [ -f "$2" ] && [ ! -L "$2" ]; }; } &&
		/bin/rm -f "$2" && /bin/cat >"$2"' sh "$1" "$2"
}

rotate_label="" rotate_plist=""
mode=install_release version="" sha256="" identity="" keychain="" user="" pw_file=""
label="io.github.rossetv.icloud-mcp"
repo="rossetv/icloud-mcp"
sign_in_here=0
host=""

while [ $# -gt 0 ]; do
	case "$1" in
	--version | --sha256 | --identity | --keychain | --user | --label | --repo | --keychain-password-file | --host)
		[ $# -ge 2 ] || usage
		case "$1" in
		--version) version="$2" ;;
		--sha256) sha256="$2" ;;
		--identity) identity="$2" ;;
		--keychain) keychain="$2" ;;
		--user) user="$2" ;;
		--label) label="$2" ;;
		--repo) repo="$2" ;;
		--keychain-password-file) pw_file="$2" ;;
		--host)
			host="$2"
			# What the laptop's setup takes as a name, and never a start that ssh reads as an option.
			[[ "$host" =~ ^[A-Za-z0-9_:][A-Za-z0-9_.:-]{0,199}$ ]] || usage
			;;
		esac
		shift 2
		;;
	--make-identity | --rotate-audit | --find-my)
		[ "$mode" = install_release ] || usage
		case "$1" in
		--make-identity) mode=make_identity ;;
		--rotate-audit) mode=rotate_audit ;;
		*) mode=apply_find_my ;;
		esac
		shift
		;;
	--sign-in-here)
		sign_in_here=1
		shift
		;;
	*) usage ;;
	esac
done
[ "$sign_in_here" = 0 ] || [ "$mode" = apply_find_my ] || usage
[ -z "$host" ] || [ "$mode" = apply_find_my ] || [ "$mode" = install_release ] || usage

check_identity_args() {
	local identity_re='^[A-Za-z0-9][A-Za-z0-9 ._-]*$'
	[[ "$identity" =~ $identity_re ]] ||
		die "--identity: letters, digits, spaces, dots, dashes and underscores only"
	case "$keychain" in
	/*.keychain-db) ;;
	*) die "--keychain: must be an absolute path ending in .keychain-db" ;;
	esac
}

check_label() {
	[[ "$label" =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || die "--label: letters, digits, dots and dashes only"
}

# Sets uid and home for --user, a real account other than root.
resolve_user() {
	[[ "$user" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] || die "--user: a user name"
	uid="$(id -u "$user" 2>/dev/null)" || die "--user: no such user"
	[[ "$uid" =~ ^[0-9]+$ ]] && [ "$uid" != 0 ] || die "--user: the user the service runs as, not root"
	home="$(dscl -plist . -read "/Users/$user" NFSHomeDirectory 2>/dev/null |
		plutil -extract dsAttrTypeStandard:NFSHomeDirectory.0 raw -o - -)" || die "--user: no home folder"
	[[ "$home" = /* ]] && [ -d "$home" ] || die "--user: no home folder"
}

no_link() {
	local p
	for p; do
		[ ! -L "$p" ] || die "$p is a symbolic link"
	done
}

# The folder and every folder above it, resolved physically, must be root's and closed to group
# and others: anyone who can rename a parent can swap what is below it.
root_only_dir() {
	[ -d "$1" ] && [ ! -L "$1" ] || die "$1 is not a folder"
	local d owner perm
	d="$(cd -P "$1" && pwd -P)" || die "$1 is not a folder"
	while :; do
		read -r owner perm < <(stat -f '%u %Lp' "$d")
		[ "$owner" = 0 ] && [ $((8#$perm & 8#022)) = 0 ] || die "$d must be root's, writable by root alone"
		[ "$d" != / ] || break
		d="$(dirname "$d")"
	done
}

root_only_file() {
	[ -f "$1" ] && [ ! -L "$1" ] || die "$1 is not a plain file"
	local owner perm
	read -r owner perm < <(stat -f '%u %Lp' "$1")
	[ "$owner" = 0 ] && [ $((8#$perm & 8#022)) = 0 ] || die "$1 must be root's, writable by root alone"
}

# Root runs this script and reads its files from the checkout, so the checkout must be root's:
# clone it with sudo into a folder only root can write.
check_checkout() {
	[ "$(id -u)" = 0 ] || die "run with sudo"
	local f
	root_only_file "$here/$(basename "$0")"
	root_only_dir "$here"
	if [ "$mode" = install_release ]; then
		root_only_dir "$(dirname "$here")/packaging"
		for f in config.example.json launchagent.plist.example rotate.plist.example; do
			root_only_file "$here/$f"
		done
		root_only_file "$entitlements"
		root_only_dir "$(dirname "$helper_entitlements")"
		root_only_file "$helper_entitlements"
	fi
}

check_keychain() {
	[ -f "$keychain" ] && [ ! -L "$keychain" ] || die "--keychain: no such file"
	[ "$(stat -f '%u %Lp' "$keychain")" = "0 600" ] || die "--keychain: must be root's, mode 0600"
	root_only_dir "$(dirname "$keychain")"
}

# Sets pw from --keychain-password-file, once, before anything runs.
read_password_file() {
	[ -f "$pw_file" ] && [ ! -L "$pw_file" ] || die "--keychain-password-file: no such file"
	local owner perm
	read -r owner perm < <(stat -f '%u %Lp' "$pw_file")
	[ "$owner" = 0 ] && [ $((8#$perm & 8#177)) = 0 ] ||
		die "--keychain-password-file: must be root's, mode 0600 or stricter"
	root_only_dir "$(dirname "$pw_file")"
	case "$keychain" in *[[:space:]]*) die "--keychain: no spaces with --keychain-password-file" ;; esac
	pw="$(cat "$pw_file")"
	[[ "$pw" =~ ^[0-9A-Za-z+/=]+$ ]] || die "--keychain-password-file: letters, digits, + / = only"
}

# The password goes through printf, a shell builtin, and a pipe: never onto a command line.
# The exit status of security -i is the answer: 0 unlocked, non-zero wrong password. A prompt
# that never gets an answer is killed after 10 seconds so it cannot hang an unattended run.
unlock_keychain() {
	if [ -z "$pw_file" ]; then
		security unlock-keychain "$keychain"
		keychain_unlocked=1
		return
	fi
	keychain_unlocked=1
	local pid watchdog status=0
	printf 'unlock-keychain -p %s %s\n' "$pw" "$keychain" | security -i >/dev/null &
	pid=$!
	# Silenced: the orphaned sleep would keep a caller reading our output through a pipe waiting.
	(/bin/sleep 10 && kill "$pid" 2>/dev/null) >/dev/null 2>&1 &
	watchdog=$!
	wait "$pid" || status=$?
	kill "$watchdog" 2>/dev/null || true
	# Reaped here, or bash reports the kill in the middle of the output.
	wait "$watchdog" 2>/dev/null || true
	[ "$status" = 0 ] || die "the keychain password file does not unlock $keychain"
}

# The release workflow signs with cosign 3, whose bundle format older versions cannot read.
check_cosign() {
	local v
	v="$(cosign version 2>&1 | awk '$1 == "GitVersion:" {print $2}')"
	[[ "$v" =~ ^v?([0-9]+)\. ]] && [ "${BASH_REMATCH[1]}" -ge 3 ] ||
		die "cosign ${v:-of unknown version} cannot read the release's signature: install cosign 3 or later"
}

need_root() {
	[ "$(id -u)" = 0 ] || die "run with sudo"
	local tool
	for tool in "$@"; do
		command -v "$tool" >/dev/null || die "$tool not found in PATH"
	done
	work="$(mktemp -d -t icloud-mcp-install)"
}

same_plist() {
	plutil -convert xml1 -o "$work/a.xml" "$1" &&
		plutil -convert xml1 -o "$work/b.xml" "$2" &&
		cmp -s "$work/a.xml" "$work/b.xml"
}

# codesign --verify passes a signature with no sandbox at all, so what it holds is read back.
signed_with() { # path, entitlements file
	codesign -d --entitlements - --xml "$1" >"$work/signed.plist" 2>/dev/null &&
		same_plist "$work/signed.plist" "$2"
}

# Once the service is stopped, a failure puts the old app back and starts it again.
aside="$config_dir/previous"
work="" keychain_unlocked=0 new_keychain=0 trusted=0 pw=""
stopped=0 final_status="" slow_stop=0 old_pid="" first_added=0 rotation_touched=0 placed=0 agent_written=0
had_daemon=0 keeper_stopped=0 keeper_placed=0 plist_placed=0 req_placed=0 find_my_pending=0
app_requirement="" keeper_requirement="" keeper_public_key="" keeper_login=""
find_my_on() {
	[ "$(plutil -extract find_my.on raw -o - "$config" 2>/dev/null)" = true ]
}

# The app's reader takes only strict JSON, and find_my with on and family alone. plutil, which
# reads find_my.on here, passes trailing commas and comments.
check_config() {
	perl -MJSON::PP -0777 -e '
		my $find = JSON::PP->new->utf8->decode(<>)->{find_my} // {};
		for (keys %$find) {
			die unless /^(on|family)$/ && (!defined $find->{$_} || JSON::PP::is_bool($find->{$_}));
		}' "$config" 2>/dev/null ||
		die "the app cannot read $config: correct it, then run this again"
}

app_up() { # 10 seconds after a start, long enough for one that cannot run to have ended
	sleep 10
	case "$(launchctl print "gui/$uid/$label" 2>/dev/null || true)" in
	*"pid = "*) ;;
	*) return 1 ;;
	esac
}

keeper_loaded() {
	launchctl print "system/$keeper_label" >/dev/null 2>&1
}

# A renewal under way is given 45 seconds by the plist, so the wait is longer.
stop_keeper() {
	launchctl bootout "system/$keeper_label" 2>/dev/null || true
	for _ in $(seq 1 50); do
		keeper_loaded || return 0
		sleep 1
	done
	return 1
}

# The code requirement of a signed program: its identifier, this Mac's signing certificate and this
# very build, so that neither another program nor an older signed one passes.
requirement_of() { # path
	local info id cdhash leaf req
	info="$(codesign -dvvv "$1" 2>&1)" || die "the signature of $1 cannot be read"
	id="$(awk -F= '$1 == "Identifier" {print $2}' <<<"$info")"
	cdhash="$(awk -F= '$1 == "CDHash" {print $2}' <<<"$info")"
	rm -f "$work/cert0"
	codesign -d --extract-certificates="$work/cert" "$1" >/dev/null 2>&1 && [ -f "$work/cert0" ] ||
		die "the signing certificate of $1 cannot be read"
	leaf="$(shasum -a 1 "$work/cert0" | awk '{print $1}')"
	[[ "$id" =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ && "$cdhash" =~ ^[0-9a-f]{40}$ && "$leaf" =~ ^[0-9a-f]{40}$ ]] ||
		die "the signature of $1 gives no identifier, certificate and hash to require"
	req="identifier \"$id\" and certificate leaf = H\"$leaf\" and cdhash H\"$cdhash\""
	codesign --verify -R="$req" "$1" || die "$1 does not meet the requirement written for it"
	printf '%s\n' "$req"
}

# Administrators can write to /Applications without a password, so the app found there is approved
# only if it is whole, root's, the app by name and signed with the installed keeper's certificate. All
# of it is asked of the build app_requirement names, so an app swapped in meanwhile does not pass the keeper's door.
check_installed_app() {
	local leaf='certificate leaf = H"[0-9a-f]*"'
	[[ "$app_requirement" = "identifier \"$app_id\" and "* ]] &&
		[ "$(grep -o "$leaf" <<<"$app_requirement")" = "$(grep -o "$leaf" <<<"$keeper_requirement")" ] &&
		codesign --verify --strict --deep -R="$app_requirement" "$app" &&
		[ "$(stat -f %u "$app")" = 0 ] ||
		die "$app is not the app this installer put there: install again, then run this again"
}

sign_in_app_is_roots() {
	[ -d "$sign_in_app" ] && [ ! -L "$sign_in_app" ] && [ "$(stat -f %u "$sign_in_app")" = 0 ]
}

# Only the archive that nobody but root can change is unpacked, and nothing of it is run.
put_sign_in_app() {
	local box="$work/sign-in" old="$work/sign-in.old"
	root_only_dir "$config_dir"
	root_only_file "$sign_in_archive"
	mkdir "$box"
	tar -xzf "$sign_in_archive" -C "$box"
	[ "$(ls -A "$box")" = "$sign_in_name" ] && [ -d "$box/$sign_in_name" ] && [ ! -L "$box/$sign_in_name" ] ||
		die "$sign_in_archive does not hold $sign_in_name alone"
	chown -R root:wheel "$box/$sign_in_name"
	chmod -R go-w "$box/$sign_in_name"
	if [ -e "$sign_in_app" ] || [ -L "$sign_in_app" ]; then
		sign_in_app_is_roots || die "$sign_in_app is not this installer's"
		mv -h "$sign_in_app" "$old"
	fi
	mv -h "$box/$sign_in_name" "$sign_in_app" || {
		[ ! -e "$old" ] || mv -h "$old" "$sign_in_app"
		die "$sign_in_app could not be written"
	}
	sign_in_app_is_roots || die "$sign_in_app was changed during the install"
}

# A failure here changes neither the exit status nor what runs. It has a shell of its own, which
# ends at the first failed command: so never call this as part of a condition.
try_sign_in_app() { # what to say when it fails, what to say when it worked
	local status
	set +e
	(
		set -e
		put_sign_in_app
	)
	status=$?
	set -e
	if [ "$status" = 0 ]; then
		echo "$2"
	else
		echo "install.sh: $1" >&2
	fi
}

# One value of a record in this Mac's directory, or nothing.
dscl_value() { # record, key
	local out
	out="$(dscl . -read "$1" "$2" 2>/dev/null)" || return 0
	out="${out#dsAttrTypeNative:}"
	case "$out" in "$2: "*) echo "${out#"$2: "}" ;; esac
}

system_id() {
	[[ "$1" =~ ^[1-9][0-9]*$ ]] && [ "$1" -lt 500 ]
}

# A user or group of that name which is not what this script makes is never changed or made again.
foreign_keeper_user() {
	die "the user or group $keeper_user on this Mac is not the one this installer makes: it was left as it is"
}

check_keeper_group() { # its id
	system_id "$1" && [ "$(dscl_value "/Groups/$keeper_user" Password)" = "*" ] || foreign_keeper_user
}

check_keeper_user() { # the group's id
	local record="/Users/$keeper_user"
	check_keeper_group "$1"
	system_id "$(dscl_value "$record" UniqueID)" &&
		[ "$(dscl_value "$record" PrimaryGroupID)" = "$1" ] &&
		[ "$(dscl_value "$record" UserShell)" = /usr/bin/false ] &&
		[ "$(dscl_value "$record" Password)" = "*" ] &&
		[ "$(dscl_value "$record" NFSHomeDirectory)" = /var/empty ] || foreign_keeper_user
	case "$(dscl_value "$record" IsHidden)" in 1 | YES) ;; *) foreign_keeper_user ;; esac
}

make_group() { # id
	dscl . -create "/Groups/$keeper_user" &&
		dscl . -create "/Groups/$keeper_user" PrimaryGroupID "$1" &&
		dscl . -create "/Groups/$keeper_user" Password "*"
}

make_user() { # id, the group's id
	local record="/Users/$keeper_user"
	dscl . -create "$record" &&
		dscl . -create "$record" UniqueID "$1" &&
		dscl . -create "$record" PrimaryGroupID "$2" &&
		dscl . -create "$record" UserShell /usr/bin/false &&
		dscl . -create "$record" NFSHomeDirectory /var/empty &&
		dscl . -create "$record" Password "*" &&
		dscl . -create "$record" IsHidden 1
}

make_keeper_user() {
	local users groups gid taken id made_group=0
	users="$(dscl . -list /Users UniqueID)" || die "the users of this Mac cannot be listed"
	groups="$(dscl . -list /Groups PrimaryGroupID)" || die "the groups of this Mac cannot be listed"
	gid="$(awk -v n="$keeper_user" '$1 == n {print $2}' <<<"$groups")"
	if awk -v n="$keeper_user" '$1 == n {found = 1} END {exit !found}' <<<"$users"; then
		check_keeper_user "$gid"
		return 0
	fi
	[ -z "$gid" ] || check_keeper_group "$gid"
	# The first id from 499 down that is no user's and no other group's.
	taken="$(printf '%s\n%s\n' "$users" "$groups" | awk -v n="$keeper_user" '$1 != n {print $NF}')"
	id="${gid:-499}"
	while grep -qx -- "$id" <<<"$taken"; do
		id=$((id - 1))
		[ "$id" -gt 200 ] || die "no free user id below 500"
	done
	if [ -z "$gid" ]; then
		gid="$id" made_group=1
		make_group "$gid" || {
			dscl . -delete "/Groups/$keeper_user" || true
			die "the group $keeper_user could not be made"
		}
	fi
	# Half a user would be refused by every later run, so what this one made goes again.
	make_user "$id" "$gid" || {
		dscl . -delete "/Users/$keeper_user" || true
		[ "$made_group" = 0 ] || dscl . -delete "/Groups/$keeper_user" || true
		die "the user $keeper_user could not be made"
	}
}

# Its login, key and history: its own alone, and in no backup.
make_keeper_folder() {
	root_only_dir "$(dirname "$keeper_data")"
	[ -d "$keeper_data" ] || mkdir -m 0700 "$keeper_data"
	chown "$keeper_user:$keeper_user" "$keeper_data"
	chmod 0700 "$keeper_data"
	tmutil addexclusion "$keeper_data" ||
		echo "install.sh: $keeper_data could not be left out of Time Machine" >&2
}

make_keeper_logs() {
	local f
	for f in "$keeper_log" "$keeper_requests"; do
		[ -e "$f" ] || install -m 0600 -o "$keeper_user" -g "$keeper_user" /dev/null "$f"
	done
	chflags -h sappnd "$keeper_requests"
}

# Kept here, not in a file of its own: the installed copy of this script has none beside it.
keeper_plist_template() {
	cat <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$keeper_label</string>
	<key>UserName</key>
	<string>$keeper_user</string>
	<key>GroupName</key>
	<string>$keeper_user</string>
	<!-- 077, as the decimal number launchd reads. -->
	<key>Umask</key>
	<integer>63</integer>
	<key>MachServices</key>
	<dict>
		<key>$keeper_label</key>
		<true/>
		<key>$keeper_label.commands</key>
		<true/>
	</dict>
	<key>ExitTimeOut</key>
	<integer>45</integer>
	<key>ProgramArguments</key>
	<array/>
</dict>
</plist>
EOF
}

# Off is the same job without StartInterval: it still answers status, remove-login and
# delete-history, and nothing wakes it to ask Apple.
write_keeper_plist() { # 1 when Find My is on
	local out="$work/find-my.plist" i=0 arg
	keeper_plist_template >"$out"
	for arg in "$keeper" serve --user-id "$uid" --app "$app_requirement" --commands "$keeper_requirement"; do
		plutil -insert "ProgramArguments.$i" -string "$arg" "$out"
		i=$((i + 1))
	done
	plutil -insert StandardErrorPath -string "$keeper_log" "$out"
	[ "$1" = 0 ] || plutil -insert StartInterval -integer 300 "$out"
	plutil -lint -s "$out"
}

# The keeper's own status, asked as the server's user: the way the laptop asks it.
prove_keeper() {
	local out="$work/keeper.status" pid watchdog status=0 line
	# shellcheck disable=SC2024 # root writes both, in its own work folder
	sudo -u "#$uid" "$keeper" status >"$out" 2>"$work/keeper.err" &
	pid=$!
	(sleep 30 && kill "$pid") >/dev/null 2>&1 &
	watchdog=$!
	wait "$pid" || status=$?
	kill "$watchdog" 2>/dev/null || true
	# Reaped here, or bash reports the kill in the middle of the output.
	wait "$watchdog" 2>/dev/null || true
	[ "$status" = 0 ] || die "the Find My keeper does not answer (exit $status): $(head -n 1 "$work/keeper.err")"
	line="$(grep '^find-my-status: ' "$out" | tail -n 1 || true)"
	line="${line#find-my-status: }"
	[ "$(plutil -extract wire raw -o - - <<<"$line" 2>/dev/null)" = "$keeper_wire" ] &&
		keeper_public_key="$(plutil -extract publicKey raw -o - - <<<"$line" 2>/dev/null)" &&
		[[ "$keeper_public_key" =~ ^[A-Za-z0-9_-]{43}$ ]] ||
		die "the Find My keeper gave no status of this version with its public key"
	keeper_login="$(plutil -extract login raw -o - - <<<"$line" 2>/dev/null || true)"
}

# Makes what is missing for find_my.on as config.json has it, loads the keeper and proves that it
# answers. Never turned on: nothing at all.
set_up_find_my() { # 1 when the keeper's job is there from before
	local on=0
	! find_my_on || on=1
	[ "$on" = 1 ] || [ "$1" = 1 ] || return 0
	if [ "$on" = 1 ]; then
		make_keeper_user
		make_keeper_folder
		make_keeper_logs
	fi
	write_keeper_plist "$on"
	# Said before the stop, so that a failure from here on puts the job from before back.
	plist_placed=1
	stop_keeper || die "the Find My keeper did not stop within 50 seconds"
	install -m 0644 -o root -g wheel "$work/find-my.plist" "$keeper_plist"
	launchctl bootstrap system "$keeper_plist"
	prove_keeper
}

# Puts a file that was set aside back, or removes the one this run wrote where there was none.
put_back() { # the copy, its place, 1 when this run wrote there
	if [ -e "$1" ]; then
		mv -f -h "$1" "$2"
	elif [ "$3" = 1 ]; then
		rm -f "$2"
	fi
}
put_back_keeper() {
	local ok=1
	put_back "$aside/find-my-keeper" "$keeper" "$keeper_placed" || ok=0
	put_back "$aside/find-my.plist" "$keeper_plist" "$plist_placed" || ok=0
	put_back "$aside/find-my-keeper.req" "$keeper_req" "$req_placed" || ok=0
	[ "$ok" = 1 ]
}
start_old_keeper() {
	[ "$had_daemon" = 1 ] || return 0
	launchctl bootstrap system "$keeper_plist" 2>/dev/null && return 0
	# Refused while the job from before is still ending, and that one is about to go.
	stop_keeper && launchctl bootstrap system "$keeper_plist" 2>/dev/null
}
restore_keeper() {
	local ok=1
	if [ "$keeper_stopped$plist_placed" != 00 ]; then
		stop_keeper || ok=0
	fi
	put_back_keeper || ok=0
	start_old_keeper || ok=0
	[ "$ok" = 1 ]
}

# A failed --find-my: the app was never stopped, and the keeper's job goes back as it was.
undo_find_my() {
	local ok=1 left="and Find My does not"
	[ "$plist_placed" = 0 ] || stop_keeper || ok=0
	put_back "$work/before.plist" "$keeper_plist" "$plist_placed" || ok=0
	put_back "$work/before.req" "$keeper_req" "$req_placed" || ok=0
	[ "$plist_placed" = 0 ] || start_old_keeper || ok=0
	[ "$ok" = 1 ] || echo "install.sh: what Find My had before could not all be put back" >&2
	[ "$had_daemon$ok" != 11 ] || left="and so does Find My's keeper"
	echo "install.sh: Find My could not be set up: the app runs as before, $left" >&2
	final_status=6
}

# The plist to start the old agent from: the user's own if root can trust it, else the global one.
# A FIFO or link the owner placed is never handed to launchctl.
rollback_plist() { # prints the path; fails when there is none
	local p
	for p in "$home/Library/LaunchAgents/$label.plist" "$prefix/Library/LaunchAgents/$label.plist"; do
		if [ -f "$p" ] && [ ! -L "$p" ]; then
			echo "$p"
			return 0
		fi
	done
	return 1
}
# The rotation job and its script copy go back as they were, or go away if there were none.
restore_rotation() {
	[ "$rotation_touched" = 1 ] || return 0
	local ok=1
	launchctl bootout "system/$rotate_label" 2>/dev/null || true
	if [ -f "$aside/rotate.plist" ]; then
		install -m 0644 -o root -g wheel "$aside/rotate.plist" "$rotate_plist" || ok=0
		launchctl bootstrap system "$rotate_plist" || ok=0
	else
		rm -f "$rotate_plist" || ok=0
	fi
	if [ -f "$aside/install.sh" ]; then
		install -m 0755 -o root -g wheel "$aside/install.sh" "$config_dir/install.sh" || ok=0
	else
		rm -f "$config_dir/install.sh" || ok=0
	fi
	[ "$ok" = 1 ]
}
rollback() {
	local ok=1 rot=1 fm=1 noapp=0 kept=0 plist agents_plist="$home/Library/LaunchAgents/$label.plist"
	local global="$prefix/Library/LaunchAgents/$label.plist"
	if [ "$slow_stop" = 1 ]; then
		# Nothing was changed: the old app and its plist are as they were.
		if plist="$(rollback_plist)"; then
			launchctl bootstrap "gui/$uid" "$plist" 2>/dev/null || true
		else
			ok=0
		fi
		[ "$keeper_stopped" = 0 ] || start_old_keeper || fm=0
	else
		launchctl bootout "gui/$uid/$label" 2>/dev/null || true
		if [ -e "$aside/$app_name" ]; then
			rm -rf "$app" && mv -h "$aside/$app_name" "$app" || ok=0
		elif [ "$placed" = 0 ] && [ -e "$app" ] && [ ! -L "$app" ]; then
			# The failure came before the new app went in: the old app and its plist are still in place (a link at the path is not an app).
			kept=1
		else
			# The old agent's plist may still be here, but its app is not: the new app must not run in its place.
			noapp=1 ok=0
			rm -rf "$app" || echo "install.sh: the new app could not be removed from $app" >&2
		fi
		# The new install overwrote the user's agent plist: put the old one back, written as the user.
		if [ "$kept" = 0 ] && { [ "$ok" = 1 ] || [ "$noapp" = 1 ]; } && [ -f "$aside/agent.plist" ]; then
			owner_write "$home/Library/LaunchAgents" "$agents_plist" <"$aside/agent.plist" || ok=0
		elif [ "$kept" = 0 ] && [ "$agent_written" = 1 ] && { [ "$ok" = 1 ] || [ "$noapp" = 1 ]; } && [ -f "$global" ] && [ ! -L "$global" ]; then
			# The old agent was the global one, still in place: drop the per-user plist this install wrote.
			sudo -u "#$uid" /bin/rm -f "$agents_plist" || ok=0
		fi
		if [ "$ok" = 1 ] && plist="$(rollback_plist)"; then
			launchctl bootstrap "gui/$uid" "$plist" || ok=0
		else
			ok=0
		fi
		restore_rotation || rot=0
		restore_keeper || fm=0
	fi
	if [ "$ok" = 1 ]; then
		launchctl kickstart -k "gui/$uid/$label" || ok=0
	fi
	if [ "$ok" = 1 ]; then
		sleep 10
		local now
		now="$(launchctl print "gui/$uid/$label" 2>/dev/null || true)"
		case "$now" in
		*"pid = "*) ;;
		*) ok=0 ;;
		esac
		# A process that outlived the bootout is not a fresh start: launchd drops the service when it exits.
		if [ "$slow_stop" = 1 ] && [ -n "$old_pid" ] && [ "$(pid_of "$now")" = "$old_pid" ]; then ok=0; fi
	fi
	if [ "$ok" = 1 ] && [ "$fm" = 0 ]; then
		echo "install.sh: the install failed; the old app is back and running, but Find My's keeper could not be put back: Find My is down" >&2
		[ ! -e "$aside" ] || echo "install.sh: what was set aside is in $aside" >&2
		final_status=4
	elif [ "$ok" = 1 ] && [ "$slow_stop" = 1 ]; then
		echo "install.sh: the old app or keeper did not stop in time; it was started again and nothing changed" >&2
		final_status=5
	elif [ "$ok" = 1 ] && [ "$rot" = 1 ]; then
		rm -rf "$aside"
		echo "install.sh: the install failed; the old app is back and running" >&2
		final_status=3
	elif [ "$ok" = 1 ]; then
		echo "install.sh: the install failed; the old app is back and running, but its rotation job could not be put back" >&2
		echo "install.sh: the old rotation job and script are in $aside" >&2
		final_status=3
	elif [ "$noapp" = 1 ]; then
		echo "install.sh: the install failed and there was no old app to restore: the service is DOWN" >&2
		final_status=4
	else
		echo "install.sh: the install failed and the old app could not be put back: the service is DOWN" >&2
		[ ! -e "$aside/$app_name" ] || echo "install.sh: the old app is in $aside" >&2
		final_status=4
	fi
}
# A first install, with nothing of ours on the Mac before it, has no old app to put back: what the
# failed run added is taken away, so the failure leaves the Mac as it was. If that fails too, the
# exit says so.
undo_first() {
	local ok=1
	launchctl bootout "gui/$uid/$label" 2>/dev/null || true
	sudo -u "#$uid" /bin/rm -f "$home/Library/LaunchAgents/$label.plist" || ok=0
	if [ "$rotation_touched" = 1 ]; then
		launchctl bootout "system/$rotate_label" 2>/dev/null || true
		rm -f "$rotate_plist" "$config_dir/install.sh" || ok=0
	fi
	[ "$plist_placed" = 0 ] || stop_keeper || ok=0
	put_back_keeper || ok=0
	rm -rf "$app" "$aside" || ok=0
	if [ "$ok" != 1 ]; then
		echo "install.sh: the install failed and what it added could not be removed: the service may be running" >&2
		final_status=4
	fi
}
cleanup() {
	local status=$?
	set +e
	if [ "$status" != 0 ] && [ "$find_my_pending" = 1 ]; then
		find_my_pending=0
		undo_find_my
	elif [ "$status" != 0 ] && [ "$stopped" = 1 ]; then
		stopped=0
		rollback
	elif [ "$status" != 0 ] && [ "$first_added" = 1 ]; then
		first_added=0
		undo_first
	fi
	if [ "$keychain_unlocked" = 1 ]; then
		security lock-keychain "$keychain" || true
	fi
	# A half-made identity is removed, so --make-identity can run again.
	if [ "$status" != 0 ] && [ "$trusted" = 1 ]; then
		security remove-trusted-cert -d "$work/cert.pem" || true
	fi
	if [ "$status" != 0 ] && [ "$new_keychain" = 1 ]; then
		security delete-keychain "$keychain" 2>/dev/null || rm -f "$keychain"
	fi
	if [ -n "$work" ]; then
		rm -rf "$work"
	fi
	# A failed command's own code (5 from launchctl, say) must not pass for one of the meanings above.
	if [ "$status" != 0 ] && [ -z "$final_status" ]; then
		final_status=1
	fi
	if [ -n "$final_status" ]; then
		exit "$final_status"
	fi
}
trap cleanup EXIT

make_identity() {
	check_identity_args
	[ -z "$version$sha256$user" ] || usage
	need_root openssl security
	[ ! -e "$keychain" ] && [ ! -L "$keychain" ] || die "--keychain: $keychain already exists"
	root_only_dir "$(dirname "$keychain")"
	# A ten-year self-signed certificate: the same identity re-signs every update, so macOS
	# keeps the app's privacy permissions.
	openssl req -x509 -newkey rsa:3072 -nodes -days 3650 -subj "/CN=$identity" \
		-addext "basicConstraints=critical,CA:false" \
		-addext "keyUsage=critical,digitalSignature" \
		-addext "extendedKeyUsage=critical,codeSigning" \
		-keyout "$work/key.pem" -out "$work/cert.pem"
	new_keychain=1
	# No -p: security asks for the new keychain's password on the terminal.
	security create-keychain "$keychain"
	keychain_unlocked=1
	chmod 0600 "$keychain"
	security set-keychain-settings -l -u -t 300 "$keychain"
	security import "$work/key.pem" -k "$keychain" -t priv -x -T /usr/bin/codesign
	security import "$work/cert.pem" -k "$keychain" -t cert
	# Lets codesign use the key without a dialog; asks for the keychain password.
	security set-key-partition-list -S apple-tool:,apple: -s -t private "$keychain"
	# The admin trust domain, since codesign runs as root during the install.
	trusted=1
	security add-trusted-cert -d -r trustRoot -p codeSign -k "$keychain" "$work/cert.pem"
	security find-identity -v -p codesigning "$keychain"
	security lock-keychain "$keychain"
	keychain_unlocked=0 new_keychain=0 trusted=0
}

reflag() {
	local f
	for f in "$@"; do
		[ ! -e "$f" ] || chflags -h sappnd "$f" || true
	done
}

# The programs never rotate their logs of record: the append-only flag forbids it. This moves such a
# log aside, still append-only, and starts a new one.
move_log() { # log, what the old one is called, the owner and group of the new one
	local old
	old="$log_dir/$2-$(date -u +%Y%m%dT%H%M%SZ).log"
	[ ! -e "$old" ] && [ ! -L "$old" ] || die "$old already exists"
	# The service user owns the live log, so it must not own the file once the flag is off.
	# macOS refuses chown and chmod on an append-only file, so the flag comes off first.
	# A failure from here on puts the flag back on whichever file is left.
	set -E
	# shellcheck disable=SC2064 # the two paths are meant as they are now
	trap "reflag '$1' '$old'" ERR
	chflags -h nosappnd "$1"
	chown root:wheel "$1"
	chmod 0600 "$1"
	mv "$1" "$old"
	chflags -h sappnd "$old"
	install -m 0600 -o "$3" -g "$4" /dev/null "$1"
	chflags -h sappnd "$1"
	trap - ERR
	set +E
	echo "moved $1 to $old"
}

rotate_audit() {
	[ -z "$version$sha256$identity$keychain" ] || usage
	check_label
	resolve_user
	need_root chown chflags launchctl
	root_only_dir "$log_dir"
	[ -f "$audit" ] && [ ! -L "$audit" ] || die "$audit is not a file"
	move_log "$audit" audit "$uid" wheel
	# The program holds the old file open until it restarts.
	launchctl kickstart -k "gui/$uid/$label" 2>/dev/null ||
		echo "the service is not running; it writes to the new log when it starts"
	trim_log "$stderr_log"
	# Only where Find My was turned on. The keeper is not resident: its next start takes the new file.
	if [ -e "$keeper_requests" ] || [ -L "$keeper_requests" ]; then
		[ -f "$keeper_requests" ] && [ ! -L "$keeper_requests" ] || die "$keeper_requests is not a file"
		move_log "$keeper_requests" find-my-requests "$keeper_user" "$keeper_user"
	fi
	trim_log "$keeper_log"
}

# launchd keeps a program's error log open for appending, so a renamed file would go on growing: past
# this size it is emptied in place instead, and the writing goes on at the start.
log_max=$((10 * 1024 * 1024))
trim_log() { # path
	[ -e "$1" ] || [ -L "$1" ] || return 0
	[ -f "$1" ] && [ ! -L "$1" ] || die "$1 is not a file"
	if [ "$(stat -f %z "$1")" -gt "$log_max" ]; then
		: >"$1"
		echo "emptied $1"
	fi
}

install_release() {
	check_identity_args
	[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "--version: must be X.Y.Z"
	[[ "$sha256" =~ ^[0-9a-f]{64}$ ]] || die "--sha256: must be 64 lower-case hex digits"
	check_label
	rotate_label="$label.rotate"
	rotate_plist="$prefix/Library/LaunchDaemons/$rotate_label.plist"
	[[ "$repo" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || die "--repo: must be OWNER/REPO"
	resolve_user
	[ -f "$entitlements" ] || die "$entitlements not found: run from a checkout of the repository"
	[ -f "$helper_entitlements" ] || die "$helper_entitlements not found: run from a checkout of the repository"
	need_root curl cosign codesign security openssl plutil launchctl chflags dscl ditto sudo shasum tmutil
	check_keychain
	[ -z "$pw_file" ] || read_password_file
	check_cosign
	no_link "$app" "$config_dir" "$config" "$secret" "$log_dir" "$audit" "$stderr_log" \
		"$config_dir/install.sh" "$rotate_plist" "$aside" "$(dirname "$keeper")" "$keeper" \
		"$keeper_plist" "$keeper_req" "$keeper_data" "$keeper_log" "$keeper_requests" "$sign_in_archive"

	local arch=amd64
	if [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then
		arch=arm64
	fi
	local base="icloud-mcp-$version-darwin-$arch"
	local tarball="$work/$base.tar.gz"
	local url="https://github.com/$repo/releases/download/v$version/$base.tar.gz"
	# The release workflow runs only by hand from main (never on a tag), so this one exact
	# identity proves the release was built by this repository's CI from main.
	local cert_identity="https://github.com/$repo/.github/workflows/release.yml@refs/heads/main"

	# 1. Download, then check the pinned digest and the signature before using a byte of it.
	curl -fsSL --proto =https --retry 3 --max-time 300 --connect-timeout 20 -o "$tarball" "$url"
	curl -fsSL --proto =https --retry 3 --max-time 300 --connect-timeout 20 -o "$tarball.sigstore.json" "$url.sigstore.json"
	[ "$(shasum -a 256 "$tarball" | awk '{print $1}')" = "$sha256" ] ||
		die "sha256 of the release does not match the pinned value"
	cosign verify-blob --timeout 120s --bundle "$tarball.sigstore.json" \
		--certificate-identity "$cert_identity" \
		--certificate-oidc-issuer "$issuer" "$tarball" ||
		die "the release signature does not check"

	# 2. Unpack in the root-only work folder and check the bundle is what the release says.
	local src="$work/x/$base"
	mkdir "$work/x"
	tar -xzf "$tarball" -C "$work/x"
	[ -d "$src/$app_name" ] && [ -f "$src/entitlements.plist" ] && [ -f "$src/Info.plist" ] ||
		die "the release is missing the app, its entitlements or its Info.plist"
	cmp -s "$src/Info.plist" "$src/$app_name/Contents/Info.plist" || die "the shipped Info.plist differs from the app's"
	[ "$(plutil -extract CFBundleExecutable raw -o - "$src/Info.plist")" = "$exe_name" ] ||
		die "the app's executable is not $exe_name"
	same_plist "$src/entitlements.plist" "$entitlements" ||
		die "the release asks for other entitlements than $entitlements"
	local helper="$src/$app_name/$helper_path"
	[ -x "$helper/Contents/MacOS/photo-helper" ] && [ -f "$src/photo-helper.entitlements.plist" ] ||
		die "the release is missing the photo helper or its entitlements"
	same_plist "$src/photo-helper.entitlements.plist" "$helper_entitlements" ||
		die "the release asks for other entitlements than $helper_entitlements"
	local new_keeper="$src/find-my-keeper"
	[ -f "$new_keeper" ] && [ ! -L "$new_keeper" ] && [ -x "$new_keeper" ] ||
		die "the release is missing the Find My keeper"
	local new_archive="$src/find-my-sign-in.tar.gz"
	[ -f "$new_archive" ] && [ ! -L "$new_archive" ] ||
		die "the release is missing the Find My sign-in app"

	# 3. Re-sign with this checkout's entitlements, the helper first since the app's signature
	# seals it; the keychain is unlocked only for this step.
	unlock_keychain
	codesign --force --options runtime --timestamp=none \
		--entitlements "$helper_entitlements" -s "$identity" --keychain "$keychain" "$helper"
	codesign --force --options runtime --timestamp=none \
		--entitlements "$entitlements" -s "$identity" --keychain "$keychain" "$src/$app_name"
	# The keeper takes no entitlement at all.
	codesign --force --options runtime --timestamp=none --identifier "$keeper_label" \
		-s "$identity" --keychain "$keychain" "$new_keeper"
	security lock-keychain "$keychain"
	keychain_unlocked=0
	codesign --verify --strict --deep "$src/$app_name"
	signed_with "$helper" "$helper_entitlements" ||
		die "the helper's signed entitlements differ from $helper_entitlements"
	signed_with "$src/$app_name" "$entitlements" ||
		die "the signed entitlements differ from $entitlements"
	codesign --verify --strict "$new_keeper"
	local keeper_entitlements
	keeper_entitlements="$(codesign -d --entitlements - --xml "$new_keeper" 2>/dev/null)" &&
		[ -z "$keeper_entitlements" ] || die "the signed Find My keeper has entitlements, and it takes none"
	app_requirement="$(requirement_of "$src/$app_name")"
	keeper_requirement="$(requirement_of "$new_keeper")"

	# 4. Stage the new app in the root-only work folder, root-owned, so nothing is ever written
	# under a name in /Applications that another user could have taken.
	mkdir "$work/stage"
	local staged="$work/stage/$app_name"
	ditto "$src/$app_name" "$staged"
	chown -R root:wheel "$staged"
	chmod -R go-w "$staged"
	install -m 0755 -o root -g wheel "$new_keeper" "$work/stage/find-my-keeper"
	printf '%s\n' "$keeper_requirement" >"$work/find-my-keeper.req"
	# launchd starts the keeper from a folder only root can write, like every folder above it.
	local keeper_dir
	keeper_dir="$(dirname "$keeper")"
	if [ ! -d "$keeper_dir" ]; then
		mkdir -p "$keeper_dir"
		chown root:wheel "$keeper_dir"
		chmod 0755 "$keeper_dir"
	fi
	root_only_dir "$keeper_dir"
	# An earlier install that died with the app set aside leaves it in $aside and no app: put it
	# back first. If that fails the service is down, and the copy stays.
	if [ -e "$aside/$app_name" ] && [ ! -e "$app" ]; then
		if mv -h "$aside/$app_name" "$app"; then
			[ ! -f "$aside/agent.plist" ] || mv "$aside/agent.plist" "$work/agent.plist.old"
			put_back_keeper || die "the old Find My keeper could not be put back; it is in $aside"
		else
			echo "install.sh: the old app from an earlier failed install could not be put back: the service is DOWN" >&2
			echo "install.sh: the old app is in $aside" >&2
			final_status=4
			exit 4
		fi
	fi
	# Anything of ours already on the Mac makes this an update, even with the app gone: a failure
	# then puts back what is left and never deletes it. Only a Mac with none of it gets the undo.
	if [ -e "$app" ] || [ -e "$home/Library/LaunchAgents/$label.plist" ] || [ -L "$home/Library/LaunchAgents/$label.plist" ] ||
		[ -e "$prefix/Library/LaunchAgents/$label.plist" ] || [ -e "$rotate_plist" ] || [ -L "$rotate_plist" ] ||
		[ -e "$keeper" ] || [ -e "$keeper_plist" ] ||
		launchctl print "gui/$uid/$label" >/dev/null 2>&1; then
		stopped=1
	else
		first_added=1
	fi
	old_pid="$(pid_of "$(launchctl print "gui/$uid/$label" 2>/dev/null || true)")"
	launchctl bootout "gui/$uid/$label" 2>/dev/null || true
	wait_unloaded
	if [ -e "$keeper_plist" ]; then
		had_daemon=1 keeper_stopped=1
		stop_keeper || {
			slow_stop=1
			die "the Find My keeper did not stop within 50 seconds: run the install again"
		}
	fi
	no_link "$app"
	# The old app waits in a root-only folder until the new one runs; a failure puts it back.
	mkdir -p "$config_dir"
	chown root:wheel "$config_dir"
	chmod 0755 "$config_dir"
	rm -rf "$aside"
	mkdir -m 0700 "$aside"
	# The user's agent plist goes with it, read as the user so a link there is not followed as root.
	if [ -f "$work/agent.plist.old" ]; then
		mv "$work/agent.plist.old" "$aside/agent.plist"
	else
		# shellcheck disable=SC2024 # root writes the copy, the user reads the original
		owner_read "$home/Library/LaunchAgents/$label.plist" >"$aside/agent.plist" 2>/dev/null || : >"$aside/no-plist"
		if [ -e "$aside/no-plist" ] || [ "$(wc -c <"$aside/agent.plist")" -gt 1048576 ]; then
			rm -f "$aside/agent.plist" "$aside/no-plist"
		fi
	fi
	if [ -e "$app" ]; then
		mv -h "$app" "$aside/$app_name"
	fi
	[ ! -e "$keeper" ] || mv -h "$keeper" "$aside/find-my-keeper"
	[ ! -e "$keeper_plist" ] || mv -h "$keeper_plist" "$aside/find-my.plist"
	[ ! -e "$keeper_req" ] || mv -h "$keeper_req" "$aside/find-my-keeper.req"
	keeper_placed=1
	mv -h "$work/stage/find-my-keeper" "$keeper"
	req_placed=1
	install -m 0644 -o root -g wheel "$work/find-my-keeper.req" "$keeper_req"
	# -h: a link planted at the app's path is not followed; a planted folder fails the check after.
	placed=1
	mv -h "$staged" "$app"
	[ ! -L "$app" ] && [ "$(stat -f %u "$app")" = 0 ] || die "$app was changed during the install"

	# 5. Configuration: a root-owned folder; files are created only when absent, never overwritten.
	if [ ! -e "$config" ]; then
		install -m 0644 -o root -g wheel "$here/config.example.json" "$config"
	fi
	if [ ! -e "$secret" ]; then
		# Readable by the service user alone; openssl writes into the file made with that mode.
		install -m 0600 -o "$uid" -g wheel /dev/null "$secret"
		openssl rand -out "$secret" -hex 32
	fi

	# 6. Logs: the folder is root's, the files the user's. The audit log is append-only, so it can
	# be added to and never rewritten, truncated or removed. launchd sends the program's error
	# output to the other; the program writes only kinds of events there, never content.
	mkdir -p "$log_dir"
	chown root:wheel "$log_dir"
	chmod 0755 "$log_dir"
	if [ ! -e "$audit" ]; then
		install -m 0600 -o "$uid" -g wheel /dev/null "$audit"
	fi
	chflags -h sappnd "$audit"
	if [ ! -e "$stderr_log" ]; then
		install -m 0600 -o "$uid" -g wheel /dev/null "$stderr_log"
	fi

	# 7. LaunchAgent: the user's own, in their LaunchAgents folder, so it loads for them alone.
	# Written as the user, so root never follows a link placed there. Limited to the Aqua
	# session so it runs in the user's login session, where the privacy permissions apply.
	cp "$here/launchagent.plist.example" "$work/agent.plist"
	plutil -replace Label -string "$label" "$work/agent.plist"
	plutil -lint -s "$work/agent.plist"
	local agents="$home/Library/LaunchAgents"
	agent_written=1
	owner_write "$agents" "$agents/$label.plist" <"$work/agent.plist" ||
		die "$agents/$label.plist is not a plain file: remove it and run the install again"
	launchctl bootstrap "gui/$uid" "$agents/$label.plist"
	launchctl kickstart -k "gui/$uid/$label"

	# 8. The new agent must stay up; if it does not, the failure puts the old app back. The rotation
	# job comes only after it has.
	app_up || die "the new app is not running 10 seconds after it started"
	# Find My's keeper, where it was ever turned on: a failure here is a failure of the install.
	set_up_find_my "$had_daemon"
	# 9. Weekly rotation of the audit log and stderr.log, run by a root LaunchDaemon from a copy of
	# this script in the root-owned configuration folder, so nothing a user can write is run as root.
	# The old job and script are kept in $aside until the new ones run, so a failure here puts them back.
	[ ! -f "$rotate_plist" ] || cp "$rotate_plist" "$aside/rotate.plist"
	[ ! -f "$config_dir/install.sh" ] || cp "$config_dir/install.sh" "$aside/install.sh"
	rotation_touched=1
	install -m 0755 -o root -g wheel "$here/install.sh" "$config_dir/install.sh"
	cp "$here/rotate.plist.example" "$work/rotate.plist"
	plutil -replace Label -string "$rotate_label" "$work/rotate.plist"
	# Removed first: on an array element, plutil -replace can insert beside the old one.
	plutil -remove ProgramArguments.4 "$work/rotate.plist"
	plutil -insert ProgramArguments.4 -string "$user" "$work/rotate.plist"
	plutil -remove ProgramArguments.6 "$work/rotate.plist"
	plutil -insert ProgramArguments.6 -string "$label" "$work/rotate.plist"
	plutil -lint -s "$work/rotate.plist"
	launchctl bootout "system/$rotate_label" 2>/dev/null || true
	install -m 0644 -o root -g wheel "$work/rotate.plist" "$rotate_plist"
	launchctl bootstrap system "$rotate_plist"

	stopped=0 first_added=0
	rm -rf "$aside"
	# Earlier versions installed the agent here, for every user who logs in.
	rm -f "$prefix/Library/LaunchAgents/$label.plist"
	echo "installed $app_name $version for $user"
	keep_sign_in_app "$new_archive"
	# Turned on in config.json and never signed in: the update made the keeper, and this is the next step.
	if find_my_on && [ "$keeper_login" = none ]; then
		print_sign_in
	fi
}

# Kept for --find-my, which has no release beside it. An app this installer put on this Mac is renewed.
keep_sign_in_app() { # the release's archive
	if ! { rm -f "$sign_in_archive" && install -m 0644 -o root -g wheel "$1" "$sign_in_archive"; }; then
		echo "install.sh: the Find My sign-in app could not be kept: run the install again" >&2
		return 0
	fi
	sign_in_app_is_roots || return 0
	try_sign_in_app "$sign_in_app could not be renewed: run the Find My step with --sign-in-here" \
		"renewed $sign_in_app"
}

# The code the laptop's setup asks for: the version, the key the keeper's status gave and where ssh
# reaches this Mac. What to do with it is in the guide alone, so that nothing from here is run there.
print_sign_in() {
	local version name="$host"
	version="$(plutil -extract CFBundleShortVersionString raw -o - "$app/Contents/Info.plist" 2>/dev/null || true)"
	if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
		echo "Find My is set up. This build has no released sign-in app, so there is no code for your laptop."
		return 0
	fi
	if [ -z "$name" ]; then
		name="$(scutil --get LocalHostName 2>/dev/null || true)"
		if [[ ! "$name" =~ ^[A-Za-z0-9-]+$ ]]; then
			echo "Find My is set up, but this Mac has no local name: run the Find My step again with --host NAME."
			return 0
		fi
		name="$name.local"
	fi
	cat <<EOF
Find My is set up. To sign in from your laptop, open the project's docs/find-my.md on GitHub, "Set up the app on your laptop", and give it this code:

$version/$keeper_public_key/$user@$name
EOF
}

apply_find_my() {
	[ -z "$version$sha256$identity$keychain$pw_file" ] || usage
	check_label
	resolve_user
	need_root codesign launchctl plutil dscl shasum sudo chflags chown tmutil perl tar
	no_link "$app" "$config_dir" "$config" "$log_dir" "$keeper" "$keeper_plist" "$keeper_req" \
		"$keeper_data" "$keeper_log" "$keeper_requests"
	[ -d "$app" ] && [ -f "$keeper" ] || die "the app and its Find My keeper are not installed: update first"
	root_only_dir "$(dirname "$keeper")"
	root_only_file "$keeper"
	# Loaded, or with its plist in place for a user who is not logged in: either shows the label.
	local agent="Library/LaunchAgents/$label.plist"
	[ -e "$home/$agent" ] || [ -L "$home/$agent" ] || [ -e "$prefix/$agent" ] ||
		launchctl print "gui/$uid/$label" >/dev/null 2>&1 ||
		die "no service $label for $user: pass the --label you installed with"
	check_config
	if [ "$sign_in_here" = 1 ]; then
		find_my_on || die "--sign-in-here: Find My is off: put \"find_my\": { \"on\": true } in $config first"
		[ ! -e "$sign_in_app" ] && [ ! -L "$sign_in_app" ] || sign_in_app_is_roots ||
			die "$sign_in_app was not put there by this installer: move it to the Trash, then run this again"
	fi
	local had=0
	[ ! -f "$keeper_plist" ] || had=1
	find_my_on || [ "$had" = 1 ] ||
		die "Find My is off: put \"find_my\": { \"on\": true } in $config first"
	app_requirement="$(requirement_of "$app")"
	keeper_requirement="$(requirement_of "$keeper")"
	check_installed_app
	printf '%s\n' "$keeper_requirement" >"$work/find-my-keeper.req"
	[ "$had" = 0 ] || cp -p "$keeper_plist" "$work/before.plist"
	[ ! -f "$keeper_req" ] || cp -p "$keeper_req" "$work/before.req"
	had_daemon="$had" find_my_pending=1
	req_placed=1
	install -m 0644 -o root -g wheel "$work/find-my-keeper.req" "$keeper_req"
	set_up_find_my "$had"
	find_my_pending=0
	# The app reads the setting and the requirement when it starts. A user who is not logged in has no
	# gui domain, so there is nothing to restart, and nothing wrong with what was set up.
	if launchctl print "gui/$uid" >/dev/null 2>&1; then
		launchctl kickstart -k "gui/$uid/$label" ||
			echo "install.sh: the app could not be restarted: it takes up the change at its next start" >&2
		app_up || {
			final_status=4
			die "the app is not running after the restart: see $stderr_log, correct $config and run this again"
		}
	else
		echo "install.sh: $user is not logged in, so the app is not running: it takes up the change when they log in" >&2
	fi
	if ! find_my_on; then
		echo "Find My is off: nothing is recorded and Apple is not asked. Status, --remove-login and delete-history still work."
		return 0
	fi
	if [ "$sign_in_here" = 1 ]; then
		try_sign_in_app "Find My is set up, but its sign-in app could not be put on this Mac: install again, then run this again" \
			"The sign-in app is in $sign_in_app."
	fi
	print_sign_in
}

check_checkout
"$mode"
