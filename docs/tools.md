# Tools

## What you can undo

![Mail, notes and files that were trashed or replaced can be put back. Deleted or changed events, reminders and contacts cannot. Sent mail, texts and invitations are already with someone else.](images/undo.svg)

Mail and Notes empty their own Trash after a while. A rewritten note leaves its old text in Recently Deleted as
"Previous version of ...".

## Every tool

| | Looks | Adds or moves | Asks you first |
|---|---|---|---|
| `mail_` | `list_mailboxes` `search` `read` `inspect` `thread` `open_attachment` `new_since` `sync` | `draft_new` `draft_reply` `draft_forward` `mark_read` `flag` `move` `archive` `copy_attachment_to_app` | `send_new` `send_reply` `send_forward` `send_draft` `send_handed_files` `move_to_trash` |
| `calendar_` | `list_calendars` `find_events` `read_event` | `create_event` | `update_event` `add_attachments` `remove_attachment` `add_attendees` `delete_event` |
| `reminder_` | `list_lists` `find` | `create` | `update` `complete` `delete` |
| `contact_` | `search` `read` | `create` | `update` `delete` |
| `notes_` | `list_folders` `find` `read` | `create` | `change` `move_to_trash` |
| `drive_` | `list` `search` `read` | `create_file` `create_folder` `move` `copy_file_to_app` | `replace_file` `move_to_trash` |
| `messages_` | `list_chats` `read` `search` `new` `read_attachment` | `copy_attachment_to_app` | `send_text` `send_file` `send_handed_file` |
| `findmy_` | `devices` `locate` `history` `last_visit` | | |
| none | | `create_handed_file_link` `create_upload_link` | |

The copy tools are there once you list an app in [`upload_links`](connect.md#upload-links) or set
[`drop_secret_file`](connect.md#handed-over-files), which `create_handed_file_link` needs. `create_upload_link` needs
[`upload_secret_file`](connect.md#files-claude-uploads). The two tools that send handed files need either.
The `findmy_` tools are there once you [turn Find My on](find-my.md), and change nothing you keep.

## What to always allow

In Claude, open Customize > Connectors > the connector > Tool permissions. You may let the "Looks" and "Adds or moves"
tools always run, the copy tools, `create_handed_file_link` and `create_upload_link` among them: none of them sends
anything to anybody, though people you share a calendar or folder with see what is added there. Among the "Looks" tools
are those of [Find My](find-my.md), which say where you and your family are. With Find My on, make one exception: a
location written into a shared calendar, list or folder reaches others without a send, so keep `calendar_create_event`,
`reminder_create`, `notes_create`, `drive_create_file`, `drive_create_folder` and `drive_move` on needs approval
([why](../SECURITY.md#a-message-that-tries-to-have-you-looked-up)).

`mail_send_handed_files` and `messages_send_handed_file` may be set to always allow too. They ask their own question,
which shows the files, the recipients and the message, and nothing goes without Submit; the answer comes through the
Claude app, which this server has to trust. Keep every other "Asks you first" tool on needs approval: it has no
question of its own. Once a file is on a draft, the tools that send do not name it: read the draft in Mail before you
approve sending it.

If several people use an app you copy to, know that the link says whose account takes the file: a message that steers
Claude could have it filed in another person's. Keep the copy tools on needs approval if that matters.

## Files between apps

`mail_copy_attachment_to_app`, `drive_copy_file_to_app` and `messages_copy_attachment_to_app` copy one file into another
of your apps. They send nothing to anyone and do not ask you first, so a scheduled run can use them.

To send a person a file that another app holds, or one from mail, iCloud Drive or Messages here, or to put a file from
another app or Messages on an event, in a mail reply or in iCloud Drive:

1. `create_handed_file_link` gives a one-time link and a `file_id`.
2. The app that has the file copies it to the link.
3. `mail_send_handed_files` (up to 10 files) or `messages_send_handed_file` (one) asks you in the chat, and sends only
   on your yes. Or one of these uses the file, and asks nothing itself:
   - `calendar_add_attachments` puts it on an event (up to 10 files at once). An event with guests takes no file until
     Claude says how many there are.
   - `mail_draft_reply` and `mail_send_reply` attach it to a reply, within the 10 files and 30 MiB of all its
     attachments, and not in the last 2 minutes of the file's time. Claude has to give the file's real name with it, so
     that you see the name when you approve the call.
   - `drive_create_file` and `drive_replace_file` save it in iCloud Drive, under the name Claude gives.

   Once such a call has worked, the `file_id` is used up: another use needs a new link. If it was refused or failed, the
   file waits on, unless it was a reply that may have been sent: that uses the file up too.

For a file Claude has itself, such as a picture or PDF from the chat, `create_upload_link` takes the place of steps 1
and 2; step 3 is the same. Claude gives the file's name, `size_bytes` and `sha256` and gets a `file_id` and a command,
which it runs in its sandbox. Without the size and SHA-256 no link is made, and the answer says how to get them.

A file from mail or iCloud Drive needs no link to go on an event, nor one from mail to go in a reply.

For a person on WhatsApp, the link comes from the WhatsApp connector's `create_handed_file_link`, and that connector
sends the file. Its `send_handed_file` asks for the `sha256` that the copy tool here answers with, also in the answer
to an unclear copy of which the whole file was read for sending.

The question is written by this app. It shows each file's name, type, size, where it comes from and since when, or that
Claude uploaded it from none of your apps; each recipient's number or address, with a name only from your contacts, and
none where several contacts have it; for a group, how many are in it and how many of them are not in your contacts or in several, and for one with no name, the first three numbers or addresses and how many more; the
way it goes; the message; and for email the sender and subject.

A number or address Claude added to your contacts, or one of a contact it renamed, comes with "added to your contacts
by Claude" and the date, and in a group that person counts as not in your contacts. So check the number or address, not
the name. If the app cannot keep its note of these, the contact is changed all the same and the app's log says so: that
number or address then comes without "added to your contacts by Claude".

A yes counts once, for exactly what was shown, within 5 minutes and no later than 2 minutes before the file's time is
up. A no or a closed question sends nothing and deletes the files. No answer sends nothing. A Claude app that cannot
show the question, or a run with nobody there, gets a refusal and nothing is sent.

A link from `create_handed_file_link` lasts 15 minutes; an upload has to begin within 5 minutes of its link being made.
Either takes one file, once, and an upload link only the file it was made for. A try that stored nothing leaves the link
usable, five tries in all. A file waits until 15 minutes after its link was made, or after it arrived if the transfer
ran past that. It is deleted within 2 minutes of being used, when its time is up, and whenever the app starts.

A file is up to 30 MiB; at most 20 links and files, 200 MiB in all, are open at once. Email takes plain ASCII
addresses. A message or subject with invisible characters is refused, as is a question over 4,000 characters, where most
emoji count as two or more; in a file's name they become `_` when the file arrives. Those that emoji, Persian or Hindi
are written with stay. A message and subject are trimmed, spare spaces and more than one blank line taken out, before
the app asks; what it asks about is what goes.

A HEIC photo copied to an app listed in [`upload_jpeg`](connect.md#upload-links) arrives as a JPEG, upright and without
its place or other metadata. So does a JPEG over that app's limits, made smaller, when `heic_helper` is on. Otherwise a
photo goes as it is.

If an answer says a file may have been sent, look in Sent or in the conversation, and do not send it again. By iMessage
the file goes first, then the text; whether the text arrives is not checked.

## What may surprise you

**Mail** sends only from Mail's own addresses, and cannot answer, move or trash a message in an On My Mac mailbox.
`mail_send_draft` rebuilds the draft as plain text; to keep its formatting, send it from Mail. In a large mailbox a
search for words may stop before your oldest mail; it then says so, and Claude can go on from there. It also says how
many messages it could not read in full, such as ones that are not downloaded: the words may still be in them.

To write a mail's text, this server makes a Mail signature that holds it and removes it once the mail is sent or saved.
If a call is cut off first, a signature named `icloud-mcp body …` can stay in Mail's settings until the next mail is
made.

A search knows only the mail that Mail on this Mac has fetched, so one already in iCloud, above all in Junk, may be
missing. `mail_sync` asks Mail to fetch for every account. It only asks: its answer does not say that mail has arrived,
an account Mail cannot reach just then is skipped, and whether it brings Junk in is not confirmed.

To trace phishing or spam, `mail_inspect` shows one mail's header lines as written, each link in its HTML part with its
text and address, hidden ones too, and the addresses of its remote images. It opens none of them; they are for
reporting. It lists up to 500 headers, 500 links and 200 images, and says when it left some out, shortened one, or the
mail is not all there. It also marks links and images as possibly incomplete when the mail's headers disagree about its
body, its HTML does not fully decode, or its svg or math leaves it uncertain which links are shown. It does not look
into a mail attached to this one; it says how many there
were. `mail_read` counts the links that its text does not show, not those inside an attached mail.

`mail_read` shows only a mail's own text, and replies and forwards quote no more. It says how many mails are attached,
and `mail_open_attachment` opens them; a search for words looks inside them too. In lists and search results,
`has_attachments` is Mail's own flag and can miss an attached mail.

`mail_send_new` and `mail_draft_new` can attach a mail whole, as an `.eml` file (`attach_message`), within the 10 files
and 30 MiB of the attachments. It carries every header, your address that received it among them. A mail that Mail
keeps only in part is refused, which is common for mail with attachments, and then nothing is saved or sent.
`mail_send_draft`, and a forward that takes the original's attachments, are refused if Mail is found not to hand an
attached mail on. A draft made a moment ago may not be readable yet: it is then sent unchecked, and the answer says so.
Mail sends the `.eml` as an attached mail, which
arrives with its headers and links intact, also after `mail_send_draft`.

If Mail leaves its own copy of a sent mail in Drafts, the send tools move it to Trash and say so. Looking for it takes
some seconds; one that turns up later stays. Where it is not certain which draft is the copy, none is moved and the
answer says so.

**Calendars** treat a repeating event from one occurrence on: `this` is that one, `all` is that one and every later
one. `calendar_add_attendees` invites up to 20 people at a time, never to an event someone else organises. In a
calendar shared with you, check whose event it is: one with no guests has no organiser yet. A search covers the next 30
days unless Claude names other dates, and says which days it covered. To find an event, Claude looks up to 3 years each
way.

To be told an hour before you have to leave, say how long the journey takes. Claude sets it as the event's travel time;
alarms then count from when you leave, move when you change the travel time, and the answer says when each one rings. A
time without a time zone stays that time when you travel. A place needs its town, as for reminders; for an event with a
place macOS may add a time-to-leave alert of its own.

A repeating event is changed or deleted from an occurrence on: Claude has to say which, and the answer says what stays
and what is gone. Taking all of its past along needs your word for it. A new repeat drops occurrences you had changed
by hand on days it does not have. The calendar, the privacy and the attachments are one for the whole repeat, past
occurrences included.

`calendar_add_attachments` takes files from iCloud Drive or a mail, and ones [another app handed
over or Claude uploaded](#files-between-apps), up to 20 files and 20 MB for an event. Guests may see
them, those of a single changed occurrence too, so an event with guests takes none until Claude says how many there are.
A repeat that was cut in two before can have guests nobody could count: Claude then has to ask you about that as well.
People the calendar is shared with can also see the files. An event that someone else organises takes none.

Once files are on an event, this app deletes the copies it and macOS made on the way; after a call that did not end
well, they go within about 10 minutes.

What an answer says was kept was read back from this Mac. Whether iCloud keeps travel time and privacy is not confirmed.
After attaching files, the answer says whether iCloud has them.

Apple documents no way to invite, to attach files, or to set travel time and privacy, so a macOS update may break any of
these; the tool then says so and changes nothing.

**Reminders** due at a time without a time zone, such as a daily 10:00, stay at 10:00 when you travel. For a reminder
at a place, name its town too: Claude sends the address to Apple Maps, tells you what it found, and saves nothing while
that is in doubt. The alert comes on your iPhone, not on a Mac that stays at home. A monthly repeat on the 31st skips
the shorter months; ask for the last day instead. With an alarm before the due time, the Reminders app may list the
reminder at the alarm's time. Flags, tags, subtasks, sections, images, "When Messaging a Person", Urgent and Early
Reminder are set in the Reminders app: Claude cannot see or set them, but an alarm before the due time does what Early
Reminder does.

**Notes** are not changed or trashed when shared, or when the account has no Recently Deleted. Nor are locked notes
changed, or ones with attachments, checklists, tables or drawings. Notes answers slowly: with very many notes a search
may stop before the oldest; it then says so, and Claude can go on from there. A locked note is found by its name only.

**Drive** covers iCloud Drive, with Desktop and Documents if you sync them, but does not move files between those
three. It saves files up to 10 MB, or 30 MiB when [handed over or uploaded](#files-between-apps). Reading or copying a file that is only in iCloud downloads it first. A search looks at names, not inside files, and says which folders it could not open or
are not downloaded to this Mac.

**Find My**: `findmy_devices` gives each location with its age, and names the place only for a device you name.
`findmy_locate` makes one device find itself again. `findmy_history` and `findmy_last_visit` answer from what was
recorded on your server, so they know nothing from before it was set up. Places are named by Apple Maps. When the login
is missing or has ended, Claude says to open Find My Sign-In, and gives no link or address.
[What it records and its limits](find-my.md).

**Messages**: `messages_send_file` sends files up to 10 MB. Its temporary copy is removed 2 minutes after the send, or
within about 10 minutes if the send did not end well. A voice message comes with Apple's transcript where macOS made
one. Claude can get the words of the others too, if you [set up a transcription service](connect.md#voice-messages).
Messages deletes a voice message soon after you play it, unless you press Keep; without a transcript its words are then
gone. A search reads every message, newest first, and says so when it has to stop early; it also says how many voice
messages have no transcript to search.
