#!/bin/bash
# Removes iCloud MCP and its LaunchAgent. The configuration and the audit log stay unless
# --purge is given. The signing keychain is never touched.
#
#   sudo deploy/uninstall.sh --user someone [--label LABEL] [--purge] [--dry-run]
set -euo pipefail

app="/Applications/iCloud MCP.app"
config_dir="/Library/Application Support/icloud-mcp"
log_dir="/Library/Logs/icloud-mcp"

usage() {
	echo "usage: uninstall.sh --user USER [--label LABEL] [--purge] [--dry-run]" >&2
	exit 2
}

die() {
	echo "uninstall.sh: $*" >&2
	exit 1
}

user="" purge=0 dry_run=0
label="io.github.rossetv.icloud-mcp"

while [ $# -gt 0 ]; do
	case "$1" in
	--user | --label)
		[ $# -ge 2 ] || usage
		if [ "$1" = --user ]; then user="$2"; else label="$2"; fi
		shift 2
		;;
	--purge) purge=1; shift ;;
	--dry-run) dry_run=1; shift ;;
	*) usage ;;
	esac
done

run() {
	if [ "$dry_run" = 1 ]; then
		printf '+'
		printf ' %q' "$@"
		printf '\n'
	else
		"$@"
	fi
}

label_re='^[A-Za-z0-9][A-Za-z0-9.-]*$'
[[ "$label" =~ $label_re ]] || die "--label: letters, digits, dots and dashes only"
[ -n "$user" ] || usage
uid="$(id -u "$user" 2>/dev/null)" || die "--user: no such user"
if [ "$dry_run" = 0 ] && [ "$(id -u)" != 0 ]; then
	die "run with sudo"
fi

run launchctl bootout "gui/$uid/$label" 2>/dev/null || true
run rm -f "/Library/LaunchAgents/$label.plist"
run rm -rf "$app"
if [ "$purge" = 1 ]; then
	run rm -rf "$config_dir"
	# The log is append-only; the flag must come off before it can be removed.
	if [ "$dry_run" = 1 ] || [ -e "$log_dir/audit.log" ]; then
		run chflags nosappnd "$log_dir/audit.log"
	fi
	run rm -rf "$log_dir"
fi
echo "removed iCloud MCP for $user"
