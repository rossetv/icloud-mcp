# Tools

## What you can undo

![Mail, notes and files that were trashed or replaced can be put back. Deleted or changed events, reminders and contacts cannot. Sent mail, texts and invitations are already with someone else.](images/undo.svg)

Mail and Notes empty their own Trash after a while. A rewritten note leaves its old text in Recently Deleted as
"Previous version of ...".

## Every tool

| | Looks | Adds or moves | Asks you first |
|---|---|---|---|
| `mail_` | `list_mailboxes` `search` `read` `thread` `open_attachment` `new_since` | `draft_new` `draft_reply` `draft_forward` `mark_read` `flag` `move` `archive` `copy_attachment_to_app` | `send_new` `send_reply` `send_forward` `send_draft` `move_to_trash` |
| `calendar_` | `list_calendars` `find_events` `read_event` | `create_event` | `update_event` `add_attachments` `remove_attachment` `add_attendees` `delete_event` |
| `reminder_` | `list_lists` `find` | `create` | `update` `complete` `delete` |
| `contact_` | `search` `read` | `create` | `update` `delete` |
| `notes_` | `list_folders` `find` `read` | `create` | `change` `move_to_trash` |
| `drive_` | `list` `search` `read` | `create_file` `create_folder` `move` | `replace_file` `move_to_trash` |
| `messages_` | `list_chats` `read` `search` `new` `read_attachment` | | `send_text` `send_file` |

## What may surprise you

**Mail** sends only from Mail's own addresses, and cannot answer, move or trash a message in an On My Mac mailbox.
`mail_send_draft` rebuilds the draft as plain text; to keep its formatting, send it from Mail. In a large mailbox a
search for words may stop before your oldest mail; it then says so, and Claude can go on from there. It also says how
many messages it could not read in full, such as ones that are not downloaded: the words may still be in them.
`mail_copy_attachment_to_app` copies an attachment out of a mail into another of your apps; it sends no email. It is there only once you
[list that app](connect.md#upload-links), and does not ask you first, so a scheduled run can use it.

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

`calendar_add_attachments` takes files from iCloud Drive or a mail, up to 20 files and 20 MB for an event. Guests may see
them, those of a single changed occurrence too, so an event with guests takes none until Claude says how many there are.
A repeat that was cut in two before can have guests nobody could count: Claude then has to ask you about that as well.
People the calendar is shared with can also see the files. An event that someone else organises takes none.

What an answer says was kept was read back from this Mac. Whether iCloud keeps travel time, privacy and files is not
confirmed; an attachment shows `uploaded` once iCloud is known to have it.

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
three. It saves files up to 10 MB. A search looks at names, not inside files, and says which folders it could not open or
are not downloaded to this Mac.

**Messages** sends files up to 10 MB, and keeps a temporary copy for up to two hours. A voice message comes with
Apple's transcript where macOS made one. Claude can get the words of the others too, if you
[set up a transcription service](connect.md#voice-messages). Messages deletes a voice message soon after you play it,
unless you press Keep; without a transcript its words are then gone. A search reads every message, newest first, and
says so when it has to stop early; it also says how many voice messages have no transcript to search.
