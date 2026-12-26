#!/bin/bash
# Removes iCloud MCP and its LaunchAgent. The configuration and the audit logs stay unless
# --purge is given; the signing identity stays unless --remove-identity is given.
#
#   sudo deploy/uninstall.sh --user someone [--label LABEL] [--purge]
#     [--remove-identity --identity NAME --keychain PATH]
set -euo pipefail

# Every system path starts with this; empty except under deploy/test.
prefix="${ICLOUD_MCP_TEST_PREFIX:-}"

app="$prefix/Applications/iCloud MCP.app"
config_dir="$prefix/Library/Application Support/icloud-mcp"
log_dir="$prefix/Library/Logs/icloud-mcp"

usage() {
	cat >&2 <<'EOF'
usage: uninstall.sh --user USER [--label LABEL] [--purge]
                    [--remove-identity --identity NAME --keychain PATH]
EOF
	exit 2
}

die() {
	echo "uninstall.sh: $*" >&2
	exit 1
}

user="" identity="" keychain="" purge=0 remove_identity=0
label="io.github.rossetv.icloud-mcp"

while [ $# -gt 0 ]; do
	case "$1" in
	--user | --label | --identity | --keychain)
		[ $# -ge 2 ] || usage
		case "$1" in
		--user) user="$2" ;;
		--label) label="$2" ;;
		--identity) identity="$2" ;;
		--keychain) keychain="$2" ;;
		esac
		shift 2
		;;
	--purge) purge=1; shift ;;
	--remove-identity) remove_identity=1; shift ;;
	*) usage ;;
	esac
done

[[ "$label" =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || die "--label: letters, digits, dots and dashes only"
[[ "$user" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] || die "--user: a user name"
uid="$(id -u "$user" 2>/dev/null)" || die "--user: no such user"
[[ "$uid" =~ ^[0-9]+$ ]] && [ "$uid" != 0 ] || die "--user: the user the service runs as, not root"
home="$(dscl -plist . -read "/Users/$user" NFSHomeDirectory 2>/dev/null |
	plutil -extract dsAttrTypeStandard:NFSHomeDirectory.0 raw -o - -)" || die "--user: no home folder"
[[ "$home" = /* ]] || die "--user: no home folder"
if [ "$remove_identity" = 1 ]; then
	identity_re='^[A-Za-z0-9][A-Za-z0-9 ._-]*$'
	[[ "$identity" =~ $identity_re ]] || die "--identity: the identity's name"
	[[ "$keychain" = /*.keychain-db ]] && [ -f "$keychain" ] && [ ! -L "$keychain" ] ||
		die "--keychain: the signing keychain's path"
else
	[ -z "$identity$keychain" ] || usage
fi
[ "$(id -u)" = 0 ] || die "run with sudo"
# The path and every folder above it must be root's and closed to group and others.
root_only_path() { # a physical path
	local p="$1" owner perm
	while :; do
		read -r owner perm < <(stat -f '%u %Lp' "$p")
		[ "$owner" = 0 ] && [ $((8#$perm & 8#022)) = 0 ] || die "$p must be root's, writable by root alone"
		[ "$p" != / ] || break
		p="$(dirname "$p")"
	done
}
# Root runs this script from the checkout, and hands the keychain to security.
here="$(cd -P "$(dirname "$0")" && pwd -P)"
root_only_path "$here/$(basename "$0")"
if [ "$remove_identity" = 1 ]; then
	root_only_path "$(cd -P "$(dirname "$keychain")" && pwd -P)"
fi

launchctl bootout "gui/$uid/$label" 2>/dev/null || true
launchctl bootout "system/$label.rotate" 2>/dev/null || true
rm -f "$prefix/Library/LaunchDaemons/$label.rotate.plist" "$config_dir/install.sh"
rm -f "$log_dir/rotate.log"
# Removed as the user, so root never follows a link in the user's folder.
sudo -u "#$uid" /bin/rm -f "$home/Library/LaunchAgents/$label.plist"
# Earlier versions installed the agent here.
rm -f "$prefix/Library/LaunchAgents/$label.plist"
rm -rf "$app"
# Older installers staged the new app here.
rm -rf "$app.new"
if [ "$purge" = 1 ]; then
	rm -rf "$config_dir"
	# The logs are append-only; the flag must come off before they can be removed.
	if [ -d "$log_dir" ]; then
		chflags -R nosappnd "$log_dir"
	fi
	rm -rf "$log_dir"
fi
if [ "$remove_identity" = 1 ]; then
	cert="$(mktemp -t icloud-mcp-cert)"
	trap 'rm -f "$cert"' EXIT
	security find-certificate -c "$identity" -p "$keychain" >"$cert"
	echo "removing the code-signing trust in $identity's certificate"
	security remove-trusted-cert -d "$cert"
	echo "removing the signing keychain $keychain"
	security delete-keychain "$keychain"
fi
echo "removed iCloud MCP for $user"
# macOS made these for the sandbox, and guards them: they are left to the user.
echo "kept by macOS in $home/Library/Containers: io.github.rossetv.icloud-mcp, and io.github.rossetv.icloud-mcp.photo if the photo helper ran"
