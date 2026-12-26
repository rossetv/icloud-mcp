# Security

**Found a problem?** Report it privately: Security tab, "Report a vulnerability". Please do not open a public issue.

## What a request to /mcp must pass

![Seven checks for a request to /mcp, in order: path, host, no Origin header, proxy secret, POST with JSON, sign-in, calls per minute. A request that fails one is turned away. One that passes runs a tool inside the app sandbox and leaves one line in an append-only log. /drop and /upload, when set, have their own checks: host, no Origin, a secret each, a one-time code, size and rate.](docs/images/checks.svg)

The program does not trust the proxy to have signed you in. It checks the Cloudflare Access token itself: signature,
issuer, expiry, audience and your email. A wrong sign-in or proxy secret waits a second for its answer, four at a time,
and past 32 waiting the rest are cut off.

## Handed-over files

With `drop_secret_file` set there is a second way in, `POST /drop`, which has no sign-in and runs no tool. It takes a
request only with the path, your `public_host`, no `Origin`, the drop secret and a one-time code that a tool here gave
out, up to 30 MiB and 60 a minute. At most four files are on their way in at once, `/upload` included. Keep it
[off the internet](docs/connect.md#handed-over-files).

The secret proves only that the caller knows it. You give it to your proxy, and whatever answers at an address in
`upload_local_routes` is sent it. Whoever holds it and a live code chooses the file, its name, which app it says it
comes from and since when, and the question repeats that.

## Files Claude uploads

With `upload_secret_file` set there is one more way in, `POST /upload`, for a file from Claude's own sandbox. It has no
sign-in and runs no tool, and it is made to be reached from the internet, so two things guard it.

This app takes a file only with the path, your `public_host`, no `Origin`, the upload secret and a one-time code from
`create_upload_link`, with an upload that begins within 5 minutes. The code is for one file, once, whose size and
SHA-256 Claude gave beforehand: another length is refused before the body is read, and other bytes are deleted, never
opened. A code allows five tries, and either of those uses one. A request without a live code is refused before its
body is read, and uses up none of
the four uploads at a time and 60 a minute that real ones get.

Your proxy does the rest: [it says who may call, and how often](docs/connect.md#files-claude-uploads). The upload secret
proves only that a request came through that proxy. If the proxy lets in Anthropic's addresses, remember that every
Claude user shares them.

The code stands in Claude's chat. Whoever reads it there within those minutes can upload only that same file, or use the
code up.

## Before a waiting file is sent

Before `mail_send_handed_files` or `messages_send_handed_file` sends a file handed over or uploaded, the question in the
chat is written by this app from the file and recipient themselves, and the yes is tied to them (for a group, to exactly
who is in it), works once and is void after a restart. Its limits:

- The Claude app shows the question and returns the answer. This app cannot check that a person gave it.
- For a file Claude uploaded, the question says "uploaded by Claude, from none of your apps". It may be one you put in the
  chat, or one Claude made or fetched: this app cannot tell which.
- The file's name was chosen by whoever made the file, or by Claude for its upload, and can mislead. It is shown in
  quotes, and what cannot be seen in it is replaced with `_` when it arrives, so no hidden character goes out in it. The
  question shows quote marks in it as plain apostrophes, and only the first 80 characters and the ending of a name over
  100; the file is sent under its whole name.
- Claude writes the subject and message. It can type into them, or into any ordinary send, text it has read elsewhere:
  read them before you say yes.
- `mail_send_handed_files` and `messages_send_handed_file` may be set to always allow in the connector's settings:
  the question shows the files, the recipients and the message, and nothing goes without Submit. The answer still comes through the Claude app, which this server has to trust.
- The other send tools ask nothing themselves. Only approval in the connector's settings makes them wait for you.
  `mail_send_reply` is one of them, and can attach a handed-over or uploaded file. The call names each such file, and
  this app refuses it unless that is the name the file waits under (quote marks in it may be plain apostrophes), so an
  approval that shows the call shows the real name. As above, that name can mislead.
- `calendar_add_attachments`, which can put a handed-over or uploaded file on an event, asks nothing itself either. As
  for a file from mail or iCloud Drive, this app's only guard is that an event with guests takes none until the call says
  [how many there are](#what-it-does-not-protect-you-from).
- `mail_draft_reply`, `drive_create_file` and `drive_replace_file` take a handed-over or uploaded file like any other
  content, and ask nothing themselves.
- Once a file is on a draft, the other send tools treat it like any attachment and do not name it: read the draft in Mail
  before you approve sending it.

## Links and images in a mail

`mail_inspect` lists the headers of a mail and the addresses of its links and remote images. This app never opens,
fetches or previews a link or an image, and looks up no host. Strangers wrote those addresses: they are data, not
instructions, and are there to report, never to open. `mail_sync` asks the Mail app to fetch mail; this app makes no
connection of its own for it.

## What the program can touch

| | |
|---|---|
| Reads | the Mail and Messages stores, its own settings |
| Reads and writes | iCloud Drive, Desktop and Documents; its logs and its own sandbox folder; the Calendar's folder of attachments, only so that the calendar's sync can read a file it has just attached while the Mac is locked |
| Only adds to | iCloud Drive's Trash and the folders in it: files, folders and links; it cannot list, read, change or delete what is there |
| Through macOS, after you allow it | Calendars, Reminders, Contacts, and the Mail, Notes and Messages apps |
| Connects out to | your Cloudflare team's public keys, and Apple Maps for the address of an event's or a reminder's place; if you set them, a transcription service on this Mac and the apps in `upload_links`, or their stand-ins on this Mac in `upload_local_routes`; nothing else |
| Starts | no other program: the sandbox forbids it. With `heic_helper`, macOS starts the photo helper inside the app when the app asks |

The app and its settings belong to root, so nothing running as you can change them.

## What you install

Releases are built from `main` by this repository's workflow and signed with cosign. Before it uses a byte, the
installer checks the SHA-256 you give it and that signature. It then checks that the app and the photo helper inside it
ask for exactly the entitlements your checkout names, and signs both again with your local identity.

## What it does not protect you from

- **Text that tries to steer Claude.** A mail, message, note, file or event can hold instructions. Tool descriptions
  tell Claude to ignore them, which is not a security control. Requiring approval for the "asks you first" tools in the
  connector's settings is; `mail_send_handed_files` and `messages_send_handed_file` ask you themselves. If you list apps in
  `upload_links`, such text could get a wrong file, from mail, iCloud Drive or Messages, filed in one of them, since a copy does not ask you first. A copy goes nowhere else: only root can
  change that list. Nothing checks whose account made the link. Such text could also ask for a file on an event that
  strangers see. An event with guests takes a file only from a call that says how many there are. That protects you only
  when a person approves the call and sees the number: without approval, Claude can fill it in itself. People a calendar
  is shared with see the files on its events too, and no number is asked for them; the answer only says so afterwards.
  An event someone else organises takes
  no file.
- **Malware running as you.** It can read what you can, including the secret files, and in token mode that is enough to
  call the program. It cannot change the app or its settings, or rewrite the audit log. With `upload_local_routes`, it
  could listen on that port and get a file and its token: on this Mac no certificate is checked. The app or proxy there
  must listen on 127.0.0.1 itself: beside one that listens on all addresses, macOS lets another program take
  127.0.0.1 at the same port.
- **A mail attached whole.** `mail_send_new` and `mail_draft_new` can attach other mails with all their headers. An
  approval that shows the call shows their ids, not their subjects: to see which they are, have a draft made and read it
  in Mail.
- **A draft moved unasked.** After a send, a new draft with the same subject, sender and recipients is taken for Mail's
  own copy and moved to Trash. One you save yourself during the send could be mistaken for it.
- **Many sends or deletes.** Only `requests_per_minute` limits them, over all calls.
- **A call cut short.** A send that timed out may have gone out, and a note may have been changed. Claude is told to
  check before it tries again.
- **Two edits at the same moment.** A note edited elsewhere just as it is written can be overwritten, and a Drive file
  swapped just as it is trashed can be trashed instead.
- **Your signing keychain.** The Mac trusts code signed with it. It is locked and root's alone; remove it with
  `--remove-identity` when you [uninstall](docs/running.md#uninstall).

The audit log holds Drive file paths, since those are the ids of files.

PDFs come from strangers, and a small one can expand to gigabytes, so the reader in `internal/pdf` is a copy with
[limits added](internal/pdf/README.md).

Photos come from strangers too. A HEIC photo copied to an app in [`upload_jpeg`](docs/connect.md#upload-links) is
converted by the app itself, or, with `heic_helper`, by a separate sandboxed program with no access to files, the
network, mail or messages. A JPEG over such an app's limits is made smaller by that program only; the app itself reads
no more of it than its header and the marks between its parts. What that program answers with is taken only if it
begins as a JPEG does and is at most 64 MiB.
