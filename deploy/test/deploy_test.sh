#!/bin/bash
# Checks deploy/install.sh and deploy/uninstall.sh without root, network or a keychain: every
# system tool they call is replaced by a stub that records the call, and only --dry-run and
# refused runs are exercised. Run: deploy/test/deploy_test.sh
set -uo pipefail

deploy="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

stubs="$tmp/bin"
calls="$tmp/calls"
mkdir "$stubs"
for tool in curl cosign codesign security openssl launchctl chflags ditto install chown sudo; do
	printf '#!/bin/sh\necho "%s $*" >> "%s"\n' "$tool" "$calls" >"$stubs/$tool"
	chmod +x "$stubs/$tool"
done
: >"$calls"

keychain="$tmp/signing.keychain-db"
: >"$keychain"
me="$(id -un)"
uid="$(id -u)"
sha="$(printf '%064d' 0 | tr 0 a)"
failures=0

fail() {
	echo "FAIL: $*" >&2
	failures=$((failures + 1))
}

# Runs a script with the stubs first in PATH; output in $out, status in $status.
run_script() {
	out="$(PATH="$stubs:$PATH" "$@" 2>&1)"
	status=$?
}

expect_line() { # pattern, test name
	grep -qE -- "$1" <<<"$out" || fail "$2: no line matching $1"
}

line_of() {
	grep -nE -- "$1" <<<"$out" | head -1 | cut -d: -f1
}

install_args=(--version 1.2.3 --sha256 "$sha" --identity "Local Signer" --keychain "$keychain" --user "$me")

# --- install --dry-run prints the whole install and runs none of it.
run_script "$deploy/install.sh" "${install_args[@]}" --dry-run
[ "$status" = 0 ] || fail "dry-run install: exit $status: $out"
expect_line '^\+ cosign verify-blob .*--certificate-identity https://github\.com/rossetv/icloud-mcp/\.github/workflows/release\.yml@refs/heads/main .*--certificate-oidc-issuer https://token\.actions\.githubusercontent\.com ' "signature checked against the main-branch workflow"
expect_line "check sha256 of .* is $sha" "pinned digest checked"
expect_line '^\+ codesign --force --options runtime .*--entitlements .*entitlements\.plist -s Local\\ Signer --keychain ' "re-signed with the local identity"
expect_line '^\+ security unlock-keychain [^ ]+$' "keychain unlocked with no password argument"
expect_line '^\+ security lock-keychain ' "keychain locked again"
expect_line 'check codesign -d --entitlements' "entitlements compared"
expect_line '^\+ chown -R root:wheel /Applications/iCloud\\ MCP\.app$' "app root-owned"
expect_line '^\+ chflags sappnd /Library/Logs/icloud-mcp/audit\.log$' "audit log append-only"
expect_line "^\\+ install -m 0600 -o $me -g wheel /dev/null .*gateway-secret\$" "secret readable by the user alone"
expect_line '^\+ install -m 0644 -o root -g wheel .* /Library/LaunchAgents/io\.github\.rossetv\.icloud-mcp\.plist$' "launch agent root-owned"
expect_line "^\\+ launchctl bootstrap gui/$uid /Library/LaunchAgents/" "agent bootstrapped in the user's session"
grep -q -- '-p ' <<<"$(grep -E '^\+ security (unlock|create)-keychain' <<<"$out")" && fail "a keychain password on the command line"
verify="$(line_of '^\+ cosign verify-blob')"
digest="$(line_of 'check sha256')"
for step in '^\+ codesign --force' '^\+ rm -rf /Applications/' '^\+ ditto ' '^\+ launchctl bootstrap'; do
	at="$(line_of "$step")"
	{ [ -n "$at" ] && [ "$at" -gt "$verify" ] && [ "$at" -gt "$digest" ]; } || fail "$step comes before the release is verified"
done
[ "$(line_of 'lock-keychain')" -lt "$(line_of '^\+ rm -rf /Applications/')" ] || fail "keychain still unlocked when the app is replaced"
[ -s "$calls" ] && fail "dry-run install called: $(cat "$calls")"

# --- a custom label reaches the agent file and launchctl.
run_script "$deploy/install.sh" "${install_args[@]}" --label org.example.mcp --dry-run
expect_line '^\+ plutil -replace Label -string org\.example\.mcp ' "custom label written into the agent"
expect_line "^\\+ launchctl kickstart -k gui/$uid/org\\.example\\.mcp\$" "custom label started"

# --- bad arguments are refused before anything runs.
refuse() { # test name, then the arguments
	local name="$1"
	shift
	run_script "$deploy/install.sh" "$@"
	[ "$status" != 0 ] || fail "$name: accepted"
	grep -q '^+ ' <<<"$out" && fail "$name: printed commands before refusing"
}
refuse "short digest" --version 1.2.3 --sha256 abc --identity X --keychain "$keychain" --user "$me" --dry-run
refuse "upper-case digest" --version 1.2.3 --sha256 "$(tr a A <<<"$sha")" --identity X --keychain "$keychain" --user "$me" --dry-run
refuse "version with v" --version v1.2.3 --sha256 "$sha" --identity X --keychain "$keychain" --user "$me" --dry-run
refuse "relative keychain" --version 1.2.3 --sha256 "$sha" --identity X --keychain signing.keychain-db --user "$me" --dry-run
refuse "keychain without -db" --version 1.2.3 --sha256 "$sha" --identity X --keychain "$tmp/signing.keychain" --user "$me" --dry-run
refuse "missing keychain" --version 1.2.3 --sha256 "$sha" --identity X --keychain "$tmp/none.keychain-db" --user "$me" --dry-run
refuse "identity with a slash" --version 1.2.3 --sha256 "$sha" --identity "X/CN=Y" --keychain "$keychain" --user "$me" --dry-run
refuse "unknown user" --version 1.2.3 --sha256 "$sha" --identity X --keychain "$keychain" --user no-such-user-x9 --dry-run
refuse "root as the user" --version 1.2.3 --sha256 "$sha" --identity X --keychain "$keychain" --user root --dry-run
refuse "label with a slash" "${install_args[@]}" --label ../evil --dry-run
refuse "repo with a path" "${install_args[@]}" --repo a/b/c --dry-run
refuse "unknown option" "${install_args[@]}" --force --dry-run
refuse "not root" "${install_args[@]}"
[ -s "$calls" ] && fail "a refused install called: $(cat "$calls")"

# --- --make-identity --dry-run: ten-year code-signing certificate, trusted for codeSign.
run_script "$deploy/install.sh" --make-identity --identity "Local Signer" --keychain "$keychain" --dry-run
[ "$status" = 0 ] || fail "dry-run make-identity: exit $status: $out"
expect_line '^\+ openssl req -x509 .*-days 3650 .*extendedKeyUsage=critical.?,codeSigning' "ten-year code-signing certificate"
expect_line "^\\+ security create-keychain ${keychain//./\\.}\$" "keychain created at the absolute path with a prompted password"
expect_line '^\+ security add-trusted-cert -d -r trustRoot -p codeSign ' "certificate trusted for code signing"
expect_line '^\+ security lock-keychain ' "keychain locked at the end"
refuse "make-identity with install arguments" --make-identity --identity X --keychain "$keychain" --user "$me" --dry-run
[ -s "$calls" ] && fail "dry-run make-identity called: $(cat "$calls")"

# --- uninstall keeps the configuration and the audit log unless --purge.
run_script "$deploy/uninstall.sh" --user "$me" --dry-run
[ "$status" = 0 ] || fail "dry-run uninstall: exit $status: $out"
expect_line "^\\+ launchctl bootout gui/$uid/io\\.github\\.rossetv\\.icloud-mcp\$" "agent stopped"
expect_line '^\+ rm -rf /Applications/iCloud\\ MCP\.app$' "app removed"
grep -qE 'Application\\ Support|Logs/icloud-mcp' <<<"$out" && fail "uninstall without --purge touches the configuration or the log"
run_script "$deploy/uninstall.sh" --user "$me" --purge --dry-run
nosappnd="$(line_of 'chflags nosappnd')"
removed="$(line_of '^\+ rm -rf /Library/Logs/icloud-mcp$')"
{ [ -n "$nosappnd" ] && [ -n "$removed" ] && [ "$nosappnd" -lt "$removed" ]; } || fail "purge does not clear the append-only flag before removing the log"
run_script "$deploy/uninstall.sh" --user "$me"
[ "$status" != 0 ] || fail "uninstall ran without root"
[ -s "$calls" ] && fail "uninstall called: $(cat "$calls")"

# --- the shipped examples parse.
plutil -lint -s "$deploy/launchagent.plist.example" || fail "launch agent example does not parse"
plutil -lint -s "$deploy/config.example.json" 2>/dev/null || python3 -I -c 'import json,sys; json.load(open(sys.argv[1]))' "$deploy/config.example.json" || fail "config example does not parse"

if command -v shellcheck >/dev/null; then
	shellcheck "$deploy/install.sh" "$deploy/uninstall.sh" "$0" || fail "shellcheck"
fi

if [ "$failures" -gt 0 ]; then
	echo "$failures failed" >&2
	exit 1
fi
echo ok
