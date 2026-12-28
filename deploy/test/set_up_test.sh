#!/bin/bash
# Runs deploy/set-up-find-my.sh in a terminal of its own, on a copy in which only PATH and cosign's
# two pinned numbers are changed, with stand-ins for curl, cosign and the app. Nothing is downloaded
# and nothing is put anywhere but in a temporary folder. Run: bash deploy/test/set_up_test.sh
set -uo pipefail

deploy="$(cd -P "$(dirname "$0")/.." && pwd -P)"
repo="$(dirname "$deploy")"
tmp="$(cd "$(mktemp -d)" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT
failures=0

fail() {
	echo "FAIL: $*" >&2
	failures=$((failures + 1))
}

key="$(printf 'A%.0s' {1..43})"
good="1.2.3/$key/sam@server.example.com"
base=https://github.com/rossetv/icloud-mcp/releases/download/v1.2.3/find-my-sign-in-1.2.3.tar.gz

# --- stand-ins. Each test's folder is $T; stubs log to $T/calls and read $T/ctl.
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
# hold: says it waits, then waits for the test to have typed.
stub hold <<'EOF'
echo WAITING >/dev/tty
while [ ! -e "$T/go" ]; do /bin/sleep 0.05; done
EOF
stub curl <<EOF
while [ \$# -gt 0 ]; do
	[ "\$1" = -o ] && { out="\$2"; shift; }
	url="\$1"
	shift
done
[ ! -f "\$T/ctl/curl-holds" ] || "$stubs/hold"
[ ! -f "\$T/ctl/curl-fails" ] || [[ "\$url" != *"\$(cat "\$T/ctl/curl-fails")" ]] || exit 22
case "\$url" in
*/cosign-darwin-*) cp "\$T/ctl/cosign-download" "\$out" ;;
*.sigstore.json) echo '{}' >"\$out" ;;
*) cp "\$(cat "\$T/ctl/release")" "\$out" ;;
esac
EOF
# The same stand-in serves as Homebrew's cosign and as the downloaded one.
cosign_stub() {
	cat <<'EOF'
#!/bin/bash
echo "cosign $*" >>"$T/calls"
case "$1" in
version) echo "GitVersion:    $(cat "$T/ctl/cosign-version")" ;;
verify-blob)
	printf '%s\n' "$@" >"$T/verify-args"
	exit "$(cat "$T/ctl/cosign-status")"
	;;
esac
EOF
}
stub uname <<'EOF'
cat "$T/ctl/processor"
EOF
stub tar <<'EOF'
exec /usr/bin/tar "$@"
EOF

# The app in the archive records its arguments and, where asked, what the terminal still holds.
app_name="Find My Sign-In.app"
make_archive() { # name, version inside, more entries
	local d="$tmp/fx/$1" name="$1"
	mkdir -p "$d/$app_name/Contents/MacOS"
	cat >"$d/$app_name/Contents/MacOS/find-my-sign-in" <<'EOF'
#!/bin/bash
printf '%s\n' "$@" >"$T/app-args"
if [ -f "$T/ctl/app-reads" ] && IFS= read -r -t 1 line </dev/tty; then printf '%s\n' "$line" >"$T/app-read"; fi
[ ! -f "$T/ctl/app-holds" ] || hold
exit "$(cat "$T/ctl/app-status" 2>/dev/null || echo 0)"
EOF
	chmod +x "$d/$app_name/Contents/MacOS/find-my-sign-in"
	plutil -create xml1 "$d/$app_name/Contents/Info.plist"
	plutil -insert CFBundleShortVersionString -string "$2" "$d/$app_name/Contents/Info.plist"
	shift 2
	/usr/bin/tar -czf "$tmp/fx/$name.tar.gz" -C "$d" "$app_name" "$@"
}
mkdir -p "$tmp/fx/two/extra"
make_archive good 1.2.3
make_archive older 1.2.2
make_archive two 1.2.3 extra

# The script under test: only PATH and the two pinned numbers differ.
cosign_stub >"$tmp/cosign"
chmod +x "$tmp/cosign"
sum="$(shasum -a 256 "$tmp/cosign")"
sum="${sum%% *}"
copy="$tmp/set-up.sh"
sed -e "s|^PATH=/usr/bin:.*|PATH=$stubs:/usr/bin:/bin|" \
	-e "s|^cosign_sha256_arm64=.*|cosign_sha256_arm64=$sum|" \
	-e "s|^cosign_sha256_amd64=.*|cosign_sha256_amd64=$sum|" "$deploy/set-up-find-my.sh" >"$copy"
[ "$(diff "$deploy/set-up-find-my.sh" "$copy" | grep -c '^>')" = 3 ] || fail "the copy does not differ in three lines"
grep -qE '^cosign_sha256_(arm64|amd64)=[0-9a-f]{64}$' "$deploy/set-up-find-my.sh" || fail "no pinned numbers"
export COPY="$copy"

n=0
fresh() {
	n=$((n + 1))
	export T="$tmp/t$n"
	mkdir -p "$T/ctl" "$T/tmp"
	: >"$T/calls"
	echo "$tmp/fx/good.tar.gz" >"$T/ctl/release"
	echo arm64 >"$T/ctl/processor"
	echo v3.1.5 >"$T/ctl/cosign-version"
	echo 0 >"$T/ctl/cosign-status"
	cp "$tmp/cosign" "$T/ctl/cosign-download"
	[ -e "$stubs/cosign" ] || cp "$tmp/cosign" "$stubs/cosign"
}

# The script as the guide runs it, in a terminal that does not echo, so that the output is the
# script's own. The code goes in at the prompt.
cat >"$tmp/run.exp" <<'EOF'
set timeout 20
cd $env(T)
spawn -noecho /bin/bash -c {stty -echo; TMPDIR="$T/tmp" /bin/bash -c "$(cat "$COPY")"; echo "STATUS $?"}
expect "press Return: " {} timeout { exit 9 } eof { exit 9 }
send -- "$env(CODE)\r"
expect eof {} timeout { exit 9 }
EOF
run() { # code; output in $out, status in $status
	out="$(CODE="$1" expect -f "$tmp/run.exp" 2>&1 | tr -d '\r')"
	status="$(sed -n 's/^STATUS //p' <<<"$out")"
}

expect_nothing() { # test name: stopped, nothing opened, no folder left
	[ -n "$status" ] && [ "$status" != 0 ] || fail "$1: status '$status': $out"
	case "$out" in *"Stopped: "*"Nothing was installed or opened."*) ;; *) fail "$1: not said: $out" ;; esac
	[ ! -e "$T/app-args" ] || fail "$1: the app was run"
	[ -z "$(ls -A "$T/tmp")" ] || fail "$1: the temporary folder is left"
}
called() { grep -qE -- "$1" "$T/calls"; }

# --- a good code downloads, checks and then runs the app with exactly these arguments.
for server in sam@server.example.com sam@192.0.2.7 robin@2001:db8::7; do
	fresh
	run "1.2.3/$key/$server"
	[ "$status" = 0 ] || fail "good code, $server: status $status: $out"
	[ "$(cat "$T/app-args" 2>/dev/null)" = "$(printf '%s\n' "$server" --key "$key" --set-up)" ] ||
		fail "good code, $server: arguments: $(cat "$T/app-args" 2>/dev/null)"
	[ -z "$(ls -A "$T/tmp")" ] || fail "good code: the temporary folder is left"
done
[ "$(grep -c '^curl ' "$T/calls")" = 2 ] || fail "good code: not two downloads: $(cat "$T/calls")"
called "^curl -fsSL --proto =https -o [^ ]+ $base\$" || fail "good code: not the release's app: $(cat "$T/calls")"
called "^curl -fsSL --proto =https -o [^ ]+ $base\.sigstore\.json\$" || fail "good code: not the release's signature"
# The identity and issuer are the whole guard: exact.
want="$(printf '%s\n' verify-blob --bundle X --certificate-identity \
	https://github.com/rossetv/icloud-mcp/.github/workflows/release.yml@refs/heads/main \
	--certificate-oidc-issuer https://token.actions.githubusercontent.com X)"
[ "$(sed -e '3s/.*/X/' -e '8s/.*/X/' "$T/verify-args")" = "$want" ] || fail "cosign's arguments: $(cat "$T/verify-args")"

# Spaces and tabs copied along with the code are dropped.
fresh
run $' \t '"$good"$' \t '
[ "$status" = 0 ] || fail "blanks around the code: status $status: $out"

# --- a code that is not one runs nothing, asks nothing of the network and is not shown.
long="1.2.$(printf '1%.0s' {1..401})"
long="${long:0:$((401 - ${#key} - 3))}/$key/h"
[ "${#long}" = 401 ] || fail "the long code is ${#long} characters"
esc="$(printf '\033')"
for code in \
	"1.2.3/$key/sam@PWNED;touch PWNED" \
	"1.2.3/$key/\$(touch PWNED)" \
	"1.2.3/$key/\`touch PWNED\`" \
	"1.2.3/$key/\"PWNED\"" \
	"1.2.3/$key/'PWNED'" \
	"1.2.3/$key/sam@server PWNED" \
	"1.2.3/$key/PWNED${esc}[31m" \
	"1.2.3/$key/PWNED/x" \
	"1.2.3/$key/../PWNED" \
	"1.2.3/$key/-oProxyCommand=PWNED" \
	"1.2.3/$key/sam@-PWNED" \
	"1.2.3/$key/-PWNED@host" \
	"1.2.3/$key/" \
	"1.2.3/${key}PWNED/host" \
	"1.2.3/${key%A}+/PWNED" \
	"1.2/$key/PWNED" \
	"1.2.3-PWNED/$key/host" \
	"../1.2.3/$key/PWNED" \
	"1.2.3/$key/$(printf 'h%.0s' {1..256})" \
	"$long" \
	""; do
	fresh
	run "$code"
	expect_nothing "code '$code'"
	[ ! -s "$T/calls" ] || fail "code '$code': something was run: $(cat "$T/calls")"
	[ ! -e "$T/PWNED" ] || fail "code '$code': it was run by the shell"
	case "$out" in *PWNED* | *"$key"*) fail "code '$code': shown: $out" ;; esac
done

# --- cosign: Homebrew's at 3 or later, else the pinned release for this processor.
fresh
rm "$stubs/cosign"
run "$good"
[ "$status" = 0 ] || fail "no cosign: status $status: $out"
called "^curl .* https://github.com/sigstore/cosign/releases/download/v[0-9.]+/cosign-darwin-arm64\$" || fail "no cosign: $(cat "$T/calls")"
fresh
echo v2.6.1 >"$T/ctl/cosign-version"
echo x86_64 >"$T/ctl/processor"
run "$good"
[ "$status" = 0 ] || fail "cosign 2: status $status: $out"
called "^curl .*/cosign-darwin-amd64\$" || fail "cosign 2 on Intel: $(cat "$T/calls")"
fresh
rm "$stubs/cosign"
echo 'exit 0' >>"$T/ctl/cosign-download"
run "$good"
expect_nothing "another cosign than the pinned one"
called "^cosign " && fail "another cosign than the pinned one: it was run"
called "find-my-sign-in" && fail "another cosign than the pinned one: the app was fetched"

# --- nothing is unpacked before the signature holds, and nothing opened unless the app is the one.
fresh
echo 1 >"$T/ctl/cosign-status"
run "$good"
expect_nothing "refused signature"
called "^tar " && fail "refused signature: unpacked"
for which in older two; do
	fresh
	echo "$tmp/fx/$which.tar.gz" >"$T/ctl/release"
	run "$good"
	expect_nothing "archive '$which'"
done
for url in .tar.gz .sigstore.json; do
	fresh
	echo "$url" >"$T/ctl/curl-fails"
	run "$good"
	expect_nothing "failed download of $url"
	called "^tar " && fail "failed download of $url: unpacked"
done
fresh
echo 1 >"$T/ctl/app-status"
run "$good"
[ "$status" = 1 ] || fail "the app fails: status $status: $out"
case "$out" in *"Stopped: the app did not finish"*) ;; *) fail "the app fails: not said: $out" ;; esac

# Ctrl-C at the question.
fresh
run "$(printf '\003')"
[ ! -e "$T/app-args" ] && [ ! -s "$T/calls" ] && [ -z "$(ls -A "$T/tmp")" ] || fail "Ctrl-C at the question: $out"
case "$out" in *"Stopped: you interrupted it. Nothing was installed or opened."*) ;; *) fail "Ctrl-C at the question: not said: $out" ;; esac

# --- without a terminal it stops before anything.
fresh
out="$(cd "$T" && TMPDIR="$T/tmp" perl -MPOSIX -e 'if (fork) { wait; exit $? >> 8 } setsid; exec @ARGV' \
	/bin/bash -c "$(cat "$copy")" 2>&1 </dev/null)"
status=$?
expect_nothing "no terminal"
[ ! -s "$T/calls" ] || fail "no terminal: something was run"

# --- what is pasted or typed after the code reaches neither the app nor the shell around the script.
# The shell is interactive and has job control, as the person's has.
cat >"$tmp/type.exp" <<'EOF'
set timeout 20
cd $env(T)
spawn -noecho /bin/bash --norc --noprofile -i
# A pasted yes that got this far would leave its mark, and not print for ever.
send -- "yes() { touch PWNED; }\r"
send -- {TMPDIR="$T/tmp" /bin/bash -c "$(cat "$COPY")"; touch over}
send -- "\r"
expect "press Return: " {} timeout { exit 9 } eof { exit 9 }
# In pieces, reading in between as a terminal does, or a long paste that reaches the shell would
# stick on its own echo. A Ctrl-C or Ctrl-Y goes alone, with a pause on both sides, as a terminal
# may deliver it: the script then has nothing left to read though more is coming.
set sent ""
foreach piece [regexp -all -inline {[^\x03\x19]{1,64}|[\x03\x19]} "$env(CODE)\r$env(PASTED)"] {
	# Faster than this and the shell loses bytes between two lines.
	if {$sent ne ""} { after 5; expect -timeout 0 -re {.+} {exp_continue} }
	if {[regexp {[\x03\x19]} $sent$piece]} { after 100 }
	send -- [set sent $piece]
}
if {$env(TYPED) ne ""} {
	expect WAITING {} timeout { exit 9 } eof { exit 9 }
	send -- "$env(TYPED)"
	after 100
	close [open go w]
}
for {set i 0} {![file exists over]} {incr i} {
	if {$i > 200} { exit 9 }
	expect -timeout 0 -re {.+} {exp_continue}
	after 100
}
send -- "echo DO''NE; exit\r"
expect DONE {} timeout { exit 9 } eof { exit 9 }
expect eof
EOF
type_into() { # pasted with the code, typed while it waits, the code if not the good one
	# The alarm is for a paste nobody reads, which would leave expect writing for ever.
	out="$(CODE="${3-$good}" PASTED="$1" TYPED="$2" perl -e 'alarm 30; exec @ARGV' \
		expect -f "$tmp/type.exp" 2>&1 | tr -d '\r')" ||
		fail "terminal test did not finish: $out"
	[ ! -e "$T/PWNED" ] || fail "a later line reached the shell: $out"
	[ ! -e "$T/app-read" ] || fail "a later line reached the app: $(cat "$T/app-read")"
	[ -z "$(ls -A "$T/tmp")" ] || fail "the temporary folder is left"
}
# The paste tests run beside one another, in the folder each had when it started.
pids=()
beside() { # command
	while [ "$(jobs -rp | grep -c .)" -ge 8 ]; do /bin/sleep 0.1; done
	(
		# shellcheck disable=SC2030 # its own count, handed back as the status
		failures=0
		"$@"
		[ "$failures" = 0 ]
	) &
	pids+=($!)
}
fresh
touch "$T/ctl/app-reads"
beside type_into $'touch PWNED\r' ""
fresh
echo 1 >"$T/ctl/cosign-status"
beside type_into $'touch PWNED\r' ""
# While it downloads, and while the app runs.
fresh
touch "$T/ctl/app-reads" "$T/ctl/curl-holds"
beside type_into "" $'touch PWNED\r'
fresh
touch "$T/ctl/app-holds"
beside type_into "" $'touch PWNED\r'
# A paste longer than the terminal holds, after a refused code and after a good one.
rows() { for _ in {1..30}; do printf '%200s\r' "$1"; done; }
blank="$(rows '')"
for code in nonsense "$good"; do
	fresh
	touch "$T/ctl/app-reads"
	beside type_into "${blank}touch PWNED"$'\r' "" "$code"
	fresh
	touch "$T/ctl/app-reads"
	beside type_into "$(rows yes)" "" "$code"
done
# A control character in the paste: Ctrl-Z, Ctrl-\, Ctrl-D.
for char in 032 034 004; do
	for code in nonsense "$good"; do
		fresh
		byte="$(printf %b "\\0$char")"
		beside type_into "$byte$blank$byte${blank}touch PWNED"$'\r' "" "$code"
	done
done
# Ctrl-C and Ctrl-Y make the terminal drop or hold back what it has, which must not pass for the
# paste's end. Ctrl-Y does so only where it keeps coming.
byte="$(printf '\003')"
keys="$(for _ in {1..10}; do printf '\031%200s\r' ''; done)"
for code in nonsense "$good"; do
	fresh
	beside type_into "$byte$blank$byte${blank}touch PWNED"$'\r' "" "$code"
done
fresh
beside type_into "${keys}touch PWNED"$'\r' "" nonsense
# One line longer than the terminal's line limit.
fresh
beside type_into "$(printf '%3000s' '')"$'\r'"${blank}touch PWNED"$'\r' ""
# Ctrl-C: stopped, the folder gone, nothing opened.
interrupted() {
	type_into "" $'\003'
	case "$out" in *"Stopped: you interrupted it. Nothing was installed or opened."*) ;; *) fail "Ctrl-C: not said: $out" ;; esac
	[ ! -e "$T/app-args" ] || fail "Ctrl-C: the app was run"
}
fresh
touch "$T/ctl/curl-holds"
beside interrupted
# shellcheck disable=SC2031
for pid in "${pids[@]}"; do wait "$pid" || failures=$((failures + 1)); done

# --- the guide's line runs what it downloads, in zsh and in bash.
line="$(grep '^/bin/bash -c ' "$repo/docs/find-my.md")"
[ "$(grep -c . <<<"$line")" = 1 ] || fail "the guide does not hold one line: $line"
mkdir "$tmp/guide"
printf '#!/bin/bash\nprintf "%%s\\n" "$*" >"%s/asked"\necho "echo the-script-ran"\n' "$tmp/guide" >"$tmp/guide/curl"
chmod +x "$tmp/guide/curl"
for shell in "/bin/zsh -f" /bin/bash; do
	rm -f "$tmp/guide/asked"
	# shellcheck disable=SC2086 # the shell and its option
	out="$(PATH="$tmp/guide:/usr/bin:/bin" $shell -c "$line" 2>&1)"
	[ "$out" = the-script-ran ] || fail "the guide's line in $shell: $out"
	[ "$(cat "$tmp/guide/asked" 2>/dev/null)" = "-fsSL --proto =https https://raw.githubusercontent.com/rossetv/icloud-mcp/main/deploy/set-up-find-my.sh" ] ||
		fail "the guide's line in $shell asks: $(cat "$tmp/guide/asked" 2>/dev/null)"
done

if command -v shellcheck >/dev/null; then
	shellcheck "$deploy/set-up-find-my.sh" "$0" || fail "shellcheck"
fi

if [ "$failures" -gt 0 ]; then
	echo "$failures failed" >&2
	exit 1
fi
echo ok
