# Security

**Found a problem?** Report it privately: Security tab, "Report a vulnerability". Please do not open a public issue.

## What a request to /mcp must pass

![Seven checks for a request to /mcp, in order: path, host, no Origin header and no Sec-Fetch-Site of a web page, proxy secret, POST with JSON, sign-in, calls per minute. A request that fails one is turned away. The page at /, and /drop and /upload, have checks of their own.](docs/images/checks.svg)

No web page can call the tools: a request with an `Origin` header is refused, and so is one whose `Sec-Fetch-Site`
header is anything but `none`. Current browsers put that header on every request a page makes to an `https` address,
and say `none` only for what a person starts themselves.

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

## Find My

Off until you [turn it on](docs/find-my.md). The login and the history are not in the app. A second, small program, the
keeper, holds them as a system user of its own (`_icloudmcp`), in a folder only that user can enter (0700). Only it
talks to Find My. The app asks it questions and gets places and times back, never the login, the key or Apple's ids.
It says where anything is or was only to the very build of the app that was installed with it, run by your user.

| Who gets in | Gets | Does not get |
|---|---|---|
| Someone who takes over the app | where every listed device is now, and its past, within the [limits below](#what-the-limits-still-let-through) | the login, the key, the history file; a way to delete or to change the login |
| Another program of your user | how the keeper is doing; it can remove the login or replace it. In token mode, with the token file, what the row above gets | the login or the history; an answer from the keeper about any location |
| Someone with a copy of the history or state file | how many devices there are and how many points each has on a day | where anything was, or the login |
| Someone with a copy of the whole folder, from a backup or the disk | everything: the key lies beside what it seals | |
| Someone with administrator rights | everything: login, key, history, and can replace the keeper | |

- **The files.** They are not in the Keychain. The separate user is what keeps your own programs out. Sealing only
  covers a file copied without the key beside it, and FileVault does the rest, for a Mac that is switched off. The
  installer leaves the folder out of Time Machine, and only warns if it cannot; other backups and disk clones may take
  it.
- **Replacing the login.** A program of your user can put in the login of another account, and that account's devices
  are then listed and recorded beside yours. `--status` shows when the login in use was signed in.
- **Where the login goes.** The keeper's own code connects only to Apple's setup and Find My hosts. macOS holds it to
  port 443 and name lookups, its own folder and request log and a few files to read, with no program to start and no
  port to listen on, but cannot hold it to a host. If macOS lacks the call for this, the keeper acts as if Find My were
  off: it does not contact Apple or record anything, its log says why, and you can still remove the login and delete the
  history.
- **What is kept of the login.** Five cookies, the token that renews it and a trust token if Apple gave one. That is
  less than a full login, but it is not limited to Find My: whoever stole it could renew it into a fuller iCloud
  session. Then [remove the login, choose "Sign Out Of All Browsers" and set a new password](docs/find-my.md#after-a-break-in).
- **On your laptop.** You sign in on Apple's page in a temporary Chrome window, and the login leaves sealed so that only
  the keeper can open it. While the window is open, another program of your user there could read the whole web session
  in its temporary profile. The profile is deleted afterwards. A sign-in program that is killed outright, or a crash or
  power cut, may leave it in your temporary folder, readable there until your next sign-in removes it.
- **The history** is kept until you [delete it](docs/find-my.md#delete), your family's too, so whoever gets
  administrator rights could get years of it. Removing the login does not delete it, and the app can still ask it.
  [Turning Find My off](docs/find-my.md#turn-it-off) stops the app asking; the files stay.
- **Find My Sign-In**, the app on your laptop, takes no server, key or address from the link that opens it, asks before
  it opens Chrome, and has no field for a password. It seals the login to the key it kept for the server, and stops if
  the server shows another.
- **The log.** The keeper writes one line for each question: when, what kind, how it went and how many records it gave,
  which tells roughly how many devices there are. It holds no device or place, and without it no location is given.

### What the limits still let through

The limits are counted by the keeper and hold across restarts. They slow someone who took over the app; they do not stop
them.

| Question | Limit | Still possible |
|---|---|---|
| Where is everything now | at most 300 lookups at Apple an hour; an answer is reused for 15 seconds | following every listed device, all day |
| A fresh location | once in 2 minutes a device, 120 in 24 hours | |
| History | 7 days a question, 400 days of devices in 24 hours | more than a year of one device's past in a day |
| When was a device last at a place | 30 in 24 hours, at most 500 m around the place | checking 30 places a day against all of the history |

### A message that tries to have you looked up

A mail, message, note, file or event can ask Claude to look somebody up and send it on. The server asks nothing extra
before a send that follows a location answer. Only Claude's own judgment, and any approval the Claude app asks for,
stand in the way: [keep the send tools on needs approval](docs/tools.md#what-to-always-allow). A location written into a
shared calendar, list or folder reaches others without a send, so keep `calendar_create_event`, `reminder_create`,
`notes_create`, `drive_create_file`, `drive_create_folder` and `drive_move` on needs approval too.

### What goes to Apple Maps

To put a location in words, the app sends its coordinates to Apple Maps: for the devices you name (the first 5), for a
fresh location, for the stops in a history answer and for a last visit. A plain list of devices sends none. An address
you ask a last visit for goes there too. Like any tool's answer, what Find My says goes to Claude.

### Check your own install

The tests here cannot show what the installed file rights and signatures hold. On the server's Mac, from the checkout you
install from, as the server's user (it needs the command line tools' `clang`):

```
deploy/test/find-my-attack.sh --plant       # plants an invented value to hunt for in logs
deploy/test/find-my-attack.sh
sudo deploy/test/find-my-attack.sh --root
```

`held` means the install turned that way in away, `OPEN` that it got through and the install cannot be trusted, and
`not tried` that it proves nothing either way; some are never tried. `--root` adds what only root can see, such as the
keeper's user, the Time Machine exclusion and its listening sockets. The debugger attempt may bring up a macOS
permission dialog, and the search of the system log can take a few minutes. `--plant` leaves
`~/.icloud-mcp-attack-canary`, which you can delete afterwards.

## The Find My page

With `page_audience` set, `GET /` on your `public_host` [shows how Find My is doing](docs/connect.md#the-find-my-page).
It is off otherwise. Before it looks at anything of Find My, the program itself checks, in this order: the path is `/`
with nothing after it; the host; the proxy secret, where you set one; a `GET` with no body; a Cloudflare sign-in made
for the page's own application, by an allowed email; 30 loads a minute. A sign-in made for the page does not open
`/mcp`, nor the other way round. Without a proxy secret, as behind a plain tunnel, the sign-in is what keeps others out.

The page only shows. It has no script, form or field, its only links are the sign-in button and Refresh, a browser does
not store it or show it inside another site, and it asks the keeper only how it is doing. Whoever opens it sees the
state, when you last signed in, when Apple last replied, when a pause ends or the login ended, your email address and,
on a phone, the server's address. It shows no device, no place and nothing of your Apple Account. The button's
link says nothing but which app to open.

- A script slipped into the page cannot call the tools: the browser marks its request with `Sec-Fetch-Site`, and the
  program refuses it, whatever sign-in comes with it.
- Someone who takes over the app on the server controls what the page shows, and could show a false one that asks for
  your password. They cannot choose where Find My Sign-In sends the login.
- Someone with administrator rights on the server's Mac has the keeper's key, so can read a login you send there.

## Known limits

- Whoever took over the server's Mac could show a false page at your server's address.
  **Type your Apple password only in the Chrome window showing www.icloud.com.** The page and the app both say so.
- A malicious program already on the Mac you sign in on is not stopped by that rule. It could imitate Find My Sign-In, or
  change where the login goes, so that a genuine Apple window hands it to someone else. Close a sign-in window you did
  not start. Nothing the app does can protect a Mac that is already taken over.

## What the program can touch

| | |
|---|---|
| Reads | the Mail and Messages stores, its own settings |
| Reads and writes | iCloud Drive, Desktop and Documents; its logs and its own sandbox folder; the Calendar's folder of attachments, only so that the calendar's sync can read a file it has just attached while the Mac is locked |
| Only adds to | iCloud Drive's Trash and the folders in it: files, folders and links; it cannot list, read, change or delete what is there |
| Through macOS, after you allow it | Calendars, Reminders, Contacts, and the Mail, Notes and Messages apps |
| Asks on this Mac | with Find My on, [the keeper](#find-my), for locations |
| Connects out to | your Cloudflare team's public keys, and Apple Maps for the address of an event's or a reminder's place and for [Find My's locations](#what-goes-to-apple-maps); if you set them, a transcription service on this Mac and the apps in `upload_links`, or their stand-ins on this Mac in `upload_local_routes`; nothing else. The keeper, which is not the app, connects to Apple's Find My |
| Starts | no other program: the sandbox forbids it. With `heic_helper`, macOS starts the photo helper inside the app when the app asks |

The app, its settings and the keeper's program belong to root, so nothing running as you can change them.

## What you install

Releases are built from `main` by this repository's workflow and signed with cosign. Before it uses a byte, the
installer checks the SHA-256 you give it and that signature. It then checks that the app and the photo helper inside it
ask for exactly the entitlements your checkout names, and signs both again with your local identity. It signs Find My's
keeper with that identity too, with no entitlements.

Find My Sign-In is built by the same workflow and released beside the server, and the server's download holds the same
bytes. With `--sign-in-here`, the installer puts it from that checked download into `/Applications` on the server's Mac,
root's and signed ad hoc as released, and never starts it.

For your laptop, [one line from the guide](docs/find-my.md#set-up-the-app-on-your-laptop) runs
`deploy/set-up-find-my.sh`, and you trust three things, each for its own part:

- this repository's `main` branch on GitHub, for the script;
- the release workflow's signature, for the app: the script checks it before it unpacks a byte, with a cosign of yours
  or one whose SHA-256 the script holds;
- the server, for its own name and key, and which release of the app. The script checks the form of the code and runs nothing from it.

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
