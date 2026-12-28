#!/bin/bash
# Sets up Find My Sign-In on a laptop: asks for the code the server's installer printed, downloads
# the app from this repository's release, checks its signature and only then unpacks and opens it.
# Run it as docs/find-my.md says. The code comes from the server, so nothing in it is run or printed.
set -euo pipefail

# The repository whose releases are trusted. A fork changes this.
repo=rossetv/icloud-mcp

# cosign's own release, used where Homebrew has no cosign 3.
cosign_release=v3.1.5
cosign_sha256_arm64=35cfceffe68448019f75bcbb2c470045ee2f4264cf5ad6d564f08f327f97d13f
cosign_sha256_amd64=8b6133ebdaf1e5c50df1eb4602d242a0581b63bbcf5fff3883148781cba71403

# The system's folders, then Homebrew's for cosign.
PATH=/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin:/usr/local/bin
export PATH LC_ALL=C
umask 077

app_name="Find My Sign-In.app"
work="" tty_was=""

# Throws away what was typed or pasted and not yet read, so that no line reaches the shell. A long
# paste is still arriving, so it reads until the terminal has been quiet for 0.3 s. A pasted Ctrl-C
# or Ctrl-Y must be plain text meanwhile (-isig): as a key it can end the read with more to come.
flush() {
	[ -n "$tty_was" ] || return 0
	stty -icanon -isig -echo min 0 time 3 </dev/tty 2>/dev/null && cat </dev/tty >/dev/null 2>&1 || true
	stty "$tty_was" </dev/tty 2>/dev/null || true
}

# A second Ctrl-C must not cut the emptying short on the way out.
cleanup() {
	trap '' INT TERM HUP
	flush
	[ -z "$work" ] || rm -rf "$work"
}

# Cleans up before the exit: a signal that lands as the exit's own cleanup starts would skip it.
stop() {
	cleanup
	echo "Stopped: $1. Nothing was installed or opened." >&2
	exit 1
}

fetch() { # url, file
	curl -fsSL --proto '=https' -o "$2" "$1" || stop "a download failed"
}

# Sets cosign: Homebrew's if it is version 3 or later, else the pinned release.
find_cosign() {
	local version arch sum got
	if cosign="$(command -v cosign)"; then
		version="$("$cosign" version 2>&1 | awk '$1 == "GitVersion:" {print $2}')" || version=""
		[[ "$version" =~ ^v?([0-9]+)\. ]] && [ "${BASH_REMATCH[1]}" -ge 3 ] && return 0
	fi
	case "$(uname -m)" in
	arm64) arch=arm64 sum=$cosign_sha256_arm64 ;;
	x86_64) arch=amd64 sum=$cosign_sha256_amd64 ;;
	*) stop "this is not a Mac with an arm64 or Intel processor" ;;
	esac
	cosign="$work/cosign"
	echo "Downloading cosign, which checks the app."
	fetch "https://github.com/sigstore/cosign/releases/download/$cosign_release/cosign-darwin-$arch" "$cosign"
	got="$(shasum -a 256 "$cosign")" || stop "cosign could not be checked"
	[ "${got%% *}" = "$sum" ] || stop "the downloaded cosign is not the released one"
	chmod 700 "$cosign"
}

main() {
	local code="" version key server url archive app program inside
	trap cleanup EXIT
	trap 'echo >&2; stop "you interrupted it"' INT TERM HUP
	# A pasted Ctrl-Z or Ctrl-\ would hand the rest of the paste to the shell.
	trap '' TSTP QUIT

	tty_was="$( (stty -g </dev/tty) 2>/dev/null)" || stop "this needs a Terminal to ask you for the code"
	printf 'Paste the code the installer printed, then press Return: ' >/dev/tty
	IFS=$' \t' read -r code </dev/tty || stop "no code was given"
	flush

	# X.Y.Z/KEY/[USER@]HOST and nothing else. The name is never taken by ssh for an option.
	local form='^([0-9]+\.[0-9]+\.[0-9]+)/([A-Za-z0-9_-]{43})/(([A-Za-z0-9_:][A-Za-z0-9_.:-]*@)?[A-Za-z0-9_:][A-Za-z0-9_.:-]*)$'
	[ "${#code}" -le 400 ] && [[ "$code" =~ $form ]] ||
		stop "that is not a code from the installer: copy the whole line"
	version="${BASH_REMATCH[1]}" key="${BASH_REMATCH[2]}" server="${BASH_REMATCH[3]}"
	[ "${#server}" -le 255 ] || stop "that is not a code from the installer: the server's name is too long"

	work="$(mktemp -d "${TMPDIR:-/tmp}/find-my-setup.XXXXXX")" || stop "no temporary folder could be made"
	find_cosign

	echo "Downloading the app and checking its signature."
	url="https://github.com/$repo/releases/download/v$version/find-my-sign-in-$version.tar.gz"
	archive="$work/app.tar.gz"
	fetch "$url" "$archive"
	fetch "$url.sigstore.json" "$archive.sigstore.json"
	"$cosign" verify-blob --bundle "$archive.sigstore.json" \
		--certificate-identity "https://github.com/$repo/.github/workflows/release.yml@refs/heads/main" \
		--certificate-oidc-issuer https://token.actions.githubusercontent.com "$archive" ||
		stop "the app's signature could not be confirmed"

	mkdir "$work/unpacked" || stop "no temporary folder could be made"
	tar -xzf "$archive" -C "$work/unpacked" || stop "the download could not be unpacked"
	app="$work/unpacked/$app_name"
	program="$app/Contents/MacOS/find-my-sign-in"
	[ "$(ls -A "$work/unpacked")" = "$app_name" ] && [ -d "$app" ] && [ ! -L "$app" ] && [ -f "$program" ] ||
		stop "the download does not hold the app alone"
	# A genuine but older app, published again under a newer name, fails here.
	inside="$(plutil -extract CFBundleShortVersionString raw -o - "$app/Contents/Info.plist")" ||
		stop "the app's version could not be read"
	[ "$inside" = "$version" ] || stop "the app is of another version than the code says"

	flush
	trap 'cleanup; echo >&2; echo "Stopped: you interrupted it." >&2; exit 1' INT TERM HUP
	"$program" "$server" --key "$key" --set-up || {
		echo "Stopped: the app did not finish the setup. What it says above tells why, and what it had done." >&2
		exit 1
	}
}

main
