# Connect Claude

![The hostname, your team domain, the audience tag and your email go into config.json; then Claude reaches Cloudflare at mcp.example.com/mcp, which signs you in and carries the call to iCloud MCP on your Mac. For the Find My page, a second Access application's audience tag goes into page_audience, and mcp.example.com opens the page with a sign-in of its own.](images/connect.svg)

## With Cloudflare

1. Make a Cloudflare Tunnel from `mcp.example.com` to `http://127.0.0.1:8765`.
2. In Zero Trust, add a self-hosted Access application for that hostname. Let in your email alone, and turn on
   Managed OAuth so Claude can sign in.
3. Copy the four values into the settings, and remove the `gateway_secret_file` line: a tunnel does not send that
   secret, so every call would be refused.

   ```
   sudo nano "/Library/Application Support/icloud-mcp/config.json"
   launchctl kickstart -k "gui/$(id -u)/io.github.rossetv.icloud-mcp"
   ```
4. In Claude, open Settings, Connectors, and add a custom connector for `https://mcp.example.com/mcp`.

If it does not start, `/Library/Logs/icloud-mcp/stderr.log` names the setting that is wrong.

## With your own reverse proxy

Keep the `gateway_secret_file` line, and have the proxy send that file's contents with every call. In Caddy:

```
mcp.example.com {
	reverse_proxy 127.0.0.1:8765 {
		header_up X-Gateway-Secret "<contents of gateway-secret>"
	}
}
```

Another proxy must also pass the `Host` header on unchanged. Someone still has to sign you in: Cloudflare Access in
front of the proxy, or a token.

## The Find My page

With Cloudflare, `https://mcp.example.com` itself can show how [Find My](find-my.md) is doing, with a button that
opens the sign-in app. It shows no location and changes nothing. It is off until you turn it on, and a server with a
token cannot have it. Connect Claude first, then:

1. In Zero Trust, add the path `mcp` to the hostname of the Access application you have. It keeps its audience tag, so
   `audience` stays as it is.
2. Add a second self-hosted Access application for `mcp.example.com` with no path, and let in your email alone. The
   more specific path wins, so `/mcp` stays with the first.
3. Under `cloudflare` in the settings, put the second application's audience tag in `page_audience`, then
   [restart](#with-cloudflare):

   ```json
   "page_audience": "<audience tag of the second application>"
   ```

The two tags must differ, and the email Cloudflare lets in must be one of `allowed_emails`. Versions from before the
page do not start with `page_audience`, so take it out before you go back to one.

If the page shows "[email protected]" in place of your address, turn off Email Address Obfuscation for that host in
Cloudflare.

A tunnel needs nothing more. A proxy of your own must pass `/` as well as `/mcp`, with the same `Host` and secret, and
should not pass cookies on: in Caddy, add `header_up -Cookie` inside `reverse_proxy`.

## With a token

Make one:

```
cd "/Library/Application Support/icloud-mcp"
sudo install -m 0600 -o "$(id -un)" -g wheel /dev/null token
openssl rand -hex 32 | sudo tee token >/dev/null
```

Replace the whole `auth` block, restart, and add the server to Claude Code:

```json
"auth": { "mode": "token", "token_file": "/Library/Application Support/icloud-mcp/token" }
```

```
claude mcp add --transport http icloud https://mcp.example.com/mcp --header "Authorization: Bearer <token>"
```

Whether Claude's own connector screen takes a token is not confirmed. Use Cloudflare there.

## Every setting

The installer writes `config.json` once and never overwrites it. Only root may be able to change it.

| Setting | Default | |
|---|---|---|
| `listen` | `127.0.0.1:8765` | loopback only, unless `allow_non_loopback` is `true` |
| `public_host` | | the hostname Claude calls; any other is refused |
| `auth` | `cloudflare` | `cloudflare` or `token`, never both |
| `auth.cloudflare.page_audience` | `""` | optional; turns on [the Find My page](#the-find-my-page) |
| `gateway_secret_file` | made for you | optional; the secret your proxy sends |
| `audit_log` | `/Library/Logs/icloud-mcp/audit.log` | |
| `transcribe_url` | | optional; see [Voice messages](#voice-messages) |
| `upload_links` | `[]` | optional; see [Upload links](#upload-links) |
| `upload_local_routes` | `{}` | optional; the same apps, reached on this Mac; see [Upload links](#upload-links) |
| `upload_jpeg` | `{}` | optional; apps that get a HEIC photo as a JPEG, and how large a photo they take; see [Upload links](#upload-links) |
| `drop_secret_file` | `""` | optional; lets other apps hand files over; see [Handed-over files](#handed-over-files) |
| `upload_secret_file` | `""` | optional; lets Claude upload files from the chat; see [Files Claude uploads](#files-claude-uploads) |
| `upload_url` | `https://<public_host>/upload` | optional; the address an upload from Claude is sent to |
| `heic_helper` | `false` | optional; converts photos in a separate program; see [Upload links](#upload-links) |
| `find_my` | `{"on": false, "family": false}` | optional; where your devices, and your family's, are; see [Find My](find-my.md) |
| `limits.max_request_bytes` | 40 MiB | up to 256 MiB |
| `limits.max_response_bytes` | 8 MiB | 1 to 64 MiB; a longer answer becomes an error |
| `limits.call_timeout_seconds` | 60 | up to 600 |
| `limits.requests_per_minute` | 300 | |

A secret file has at least 32 characters, mode 0600, belongs to you, and stays in
`/Library/Application Support/icloud-mcp/`, where the Drive tools cannot read it.

## Voice messages

Where Apple made a transcript of a voice message, Claude sees it without any setup. For the rest, name a
speech-to-text service that runs on this Mac:

```json
"transcribe_url": "http://127.0.0.1:8178/v1/audio/transcriptions"
```

It gets a `POST` as OpenAI's transcription service does, with the voice message in `file`, and must answer
`{"text": "..."}`. The message comes as Apple stores it, Opus in a CAF file, and it is a stranger's file: run the
service in a container or a sandbox. Only a loopback address is allowed, so the audio does not leave this Mac unless
that service sends it on. A message that takes longer than `limits.call_timeout_seconds` fails.

## Upload links

Claude can file a mail attachment, a file in iCloud Drive or an iMessage attachment, such as a receipt, in another of
your apps, if that app's connector gives out one-time upload links such as `https://budget.example.com/drop#<token>`.
List where those links start, up to the token:

```json
"upload_links": ["https://budget.example.com/drop#", "https://archive.example.com/drop#"]
```

The file goes from this Mac straight to the app, never through Claude. Each address is `https`, with a path and a `#`
after it, and must match the start of the link letter for letter; after it comes only a token of 20 to 128 letters,
digits, `-` or `_`. List only addresses that are yours: Claude is not told to ask you before an upload.

**Updating from 0.9.0 or before?** There an address ended in `/`, with the token in the path. That version does not
start with the new settings, nor this one with the old, and an update that does not start is rolled back. So set
`"upload_links": []`, update, then write `https://budget.example.com/drop#` for `https://budget.example.com/drop/`.

The app gets one `POST` to the address before the `#`, with the token in the header `X-Upload-Token` and the file as the
body. `X-Drop-Name` holds the file's name, percent-encoded; `X-Drop-Since`, when known, the date it came in; and
`X-Drop-Place` `mail`, `drive` or `messages`. Once it has taken the file it answers 200 or 201 and a JSON object of up
to 8 KiB that is not empty and has no `error`, such as `{"id": 7}`. If it has not, it answers a 4xx and
`{"error": "what to do next"}`, with `Retry-After` in seconds, up to 300, if it wants Claude to wait. A 409 says that
this file must not be sent again by any link. A 5xx does not say that the file was not taken: once any of the file has
gone, Claude is told that it is not known whether it arrived. Three uploads run at once and others wait their turn, all
within `limits.call_timeout_seconds`.

For an app that cannot take HEIC photos, or only small ones, set limits under its address, letter for letter as in
`upload_links`:

```json
"upload_jpeg": { "https://budget.example.com/drop#": { "max_side": 3000, "max_bytes": 5000000 } }
```

A HEIC photo for that app then goes as a JPEG with no metadata, its longer side at most `max_side` pixels (`0` or left
out: 4096) and its size at most `max_bytes` (`0` or left out: no limit).

With `"heic_helper": true`, a small program inside the app does that conversion, one photo at a time, with no access to
your files, the network, mail or messages. A photo it cannot convert is refused with an error; the app never converts it
itself instead. `stderr.log` says at each start whether the helper works.

With the helper on, a JPEG over a limit that is set, `max_side` or `max_bytes`, is made smaller by it in the same way,
so its longer side is then at most 4096 where `max_side` is `0`. A JPEG inside the limits goes unchanged, as does every
JPEG for an app that sets none and every JPEG with the helper off. A JPEG with part of it missing, or without the
marker that ends it, is refused if it would be made smaller.

If the app, or a proxy in front of it, runs on this Mac, a file need not go out to the internet and back. Name its
address here for one of the `upload_links`:

```json
"upload_local_routes": { "https://budget.example.com/drop#": "http://127.0.0.1:8179/drop" }
```

Files for links that start with the first address then go to the second, a loopback address by number. The request is
the same as from outside, with `budget.example.com` as its `Host`. If nothing answers there, nothing is sent: the file
never takes the way out instead. The app or proxy there must listen on 127.0.0.1 itself, or on the number you name, and
not on all addresses: beside one that listens on `0.0.0.0`, another program of yours can take that port and get the
file.

With `drop_secret_file` set, every request to these addresses carries that secret in `X-Drop-Secret`, so name only apps
or proxies you trust with it.

## Handed-over files

To [send a file that another app holds, put it on an event or in a mail reply, or save it in iCloud
Drive](tools.md#files-between-apps), this app takes it in at `POST /drop`. Make a secret, different from the gateway's
and, in token mode, from the token:

```
cd "/Library/Application Support/icloud-mcp"
sudo install -m 0600 -o "$(id -un)" -g wheel /dev/null drop-secret
openssl rand -hex 32 | sudo tee drop-secret >/dev/null
```

```json
"drop_secret_file": "/Library/Application Support/icloud-mcp/drop-secret"
```

Then restart the app:

```
launchctl kickstart -k "gui/$(id -u)/io.github.rossetv.icloud-mcp"
```

The links are `https://mcp.example.com/drop#<code>`, with your `public_host`. Do not add that address to `upload_links`:
this app's own files stay on the Mac, and it does not start with it there. The other app, or a proxy on this Mac, posts the file to
`http://127.0.0.1:8765/drop` with:

| Header | |
|---|---|
| `Host` | your `public_host` |
| `X-Drop-Secret` | the secret |
| `X-Drop-From` | `whatsapp`, `archive` or `budget` |
| `X-Upload-Token` | the code after the `#` |
| `X-Drop-Name` | the file's name, percent-encoded UTF-8, at most 255 bytes |
| `X-Drop-Since` | optional; when the file came into that app, RFC 3339 |

The body is the file, with `Content-Length`. An answer of 201 means it waits; otherwise `{"error": "..."}` or a bare
status says it does not. A link lasts 15 minutes and takes one file, once. A try that stored nothing leaves it usable,
five tries in all; an answer that the app is busy or has no room does not count.

**`/drop` must not be reachable from outside.** A Cloudflare Tunnel or proxy for `/mcp` passes `/drop` too unless you
stop it. For a Cloudflare Tunnel, add a WAF custom rule with the action Block:

```
(http.host eq "mcp.example.com" and http.request.uri.path eq "/drop")
```

A proxy must answer 404 for `/drop`, and remove every `X-Drop-*` header that comes from outside. In Caddy, inside the
site block above:

```
respond /drop 404
reverse_proxy 127.0.0.1:8765 {
	header_up -X-Drop-*
	header_up X-Gateway-Secret "<contents of gateway-secret>"
}
```

A proxy that lets your apps in must set `X-Drop-From` itself, from which app called, never from what the caller sent.

## Files Claude uploads

To let Claude [use a file from the chat in the same ways](tools.md#files-between-apps), such as a picture or a PDF, this
app takes it in at `POST /upload`. Claude's sandbox calls from the internet and cannot sign in, so set this
up only behind a proxy of your own that can do all of the list below. A Cloudflare Tunnel straight to this app cannot:
leave the setting out there.

Claude names the file's size and SHA-256 to get a link. The link takes that exact file and no other, once, and the
upload must begin within 5 minutes. A try that stored nothing leaves it usable, five tries in all.

Make a secret, different from every other one:

```
cd "/Library/Application Support/icloud-mcp"
sudo install -m 0600 -o "$(id -un)" -g wheel /dev/null upload-secret
openssl rand -hex 32 | sudo tee upload-secret >/dev/null
```

```json
"upload_secret_file": "/Library/Application Support/icloud-mcp/upload-secret"
```

The link's command posts to `https://<public_host>/upload`. To give uploads an address of their own, name it, as
`https` with a path and no query or `#`, and have your proxy pass it to the app's `/upload`:

```json
"upload_url": "https://drop.example.com/icloud"
```

Then restart the app as above. Versions that do not know `upload_secret_file`, `upload_url` or `heic_helper` do not
start with them, so take these out before you go back to one.

**The proxy must guard that address itself.** The secret proves to this app only that a request came through your proxy,
not who sent it. For exactly its path, with no query, the proxy must:

- let in only the addresses you list, such as those Anthropic publishes and your own. Judge by the connection itself, or by
  a header that only a service in front of your proxy, such as Cloudflare, can set, never by one the caller can write.
  Every Claude user shares Anthropic's addresses, so the list alone proves nothing;
- take only a `POST` with one `X-Upload-Token` of 43 letters, digits, `-` or `_`, and a `Content-Length` of at most
  31457280 (30 MiB);
- limit how many requests come in a minute and at once, for each address and for all together;
- remove `X-Upload-Secret` and every `X-Drop-*` header that comes from outside, then add the secret itself;
- pass the body on as it arrives, without storing it first, and allow it 3 minutes;
- ask for no sign-in here, and still ask for it at `/mcp`.

What it passes on to `http://127.0.0.1:8765/upload`:

| Header | |
|---|---|
| `Host` | your `public_host` |
| `X-Upload-Secret` | the secret |
| `X-Upload-Token` | as Claude sent it |
| `Content-Length` | as Claude sent it |

The body is the file. An answer of 201 means it waits; otherwise `{"error": "..."}` says what Claude should do next.

In Claude's settings, under Capabilities, network egress must be on and must let the sandbox reach your `public_host`,
or the host in `upload_url`.
