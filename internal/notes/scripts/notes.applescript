-- Notes names its Recently Deleted folder in the user's language and marks it in no other way, so
-- this holds the name in every language Notes has.
property trashNames : {"Recently Deleted", "Apagadas", "Baru Dihapus", "Eliminadas", "Eliminades fa poc", "Eliminate", "Nedavno izbrisano", "Nedavno obrisano", "Nedávno smazané", "Nedávno vymazané", "Nemrég törölt", "Nylig slettet", "Ostatnio usunięte", "Recent verwijderd", "Recién eliminado", "Senast raderade", "Slettet for nylig", "Son Silinenler", "Suppr. récentes", "Terbaru Dipadam", "Zuletzt gelöscht", "Äskettäin poistetut", "Đã xóa gần đây", "Șterse recent", "Πρόσφατες διαγραφές", "Недавно видалені", "Недавно удаленные", "נמחקו לאחרונה", "المحذوفة مؤخرًا", "हालिया डिलीट किए गए", "ที่ลบล่าสุด", "最近删除", "最近刪除", "最近削除した項目", "최근 삭제된 항목"}

on isTrashName(pName)
	return trashNames contains pName
end isTrashName

-- Whether folder f is Recently Deleted or lies inside it. It is always at the top of its account.
on isTrash(f)
	tell application "Notes"
		set c to contents of f
		repeat
			set outer to container of c
			if class of outer is not folder then return my isTrashName(name of c)
			set c to outer
		end repeat
	end tell
end isTrash

-- Refuses (9018) when x, a note or a folder, or any folder up to its account is shared: a subfolder of
-- a shared folder may report shared=false, yet a change there reaches everyone the parent is shared with.
on refuseShared(x)
	tell application "Notes"
		set c to contents of x
		repeat
			if shared of c then error "the note or its folder is shared" number 9018
			set outer to container of c
			if class of outer is not folder then exit repeat
			set c to outer
		end repeat
	end tell
end refuseShared

-- The ids of every note in Recently Deleted.
on trashedIds()
	set out to {}
	tell application "Notes"
		repeat with f in folders
			if my isTrash(f) then set out to out & (id of notes of f)
		end repeat
	end tell
	return out
end trashedIds

on folderWithId(folderID)
	tell application "Notes"
		set f to first folder whose id is folderID
		if my isTrash(f) then error "that folder is Recently Deleted" number 9012
		return f
	end tell
end folderWithId

-- Deleting a note that is in Recently Deleted erases it, and so may deleting one of an account that
-- has no such folder: those notes have ids of another kind.
on refuseUnrecoverable(nid)
	if nid does not contain "/ICNote/" then error "no Recently Deleted for this note" number 9013
	if my trashedIds() contains nid then error "already in Recently Deleted" number 9011
end refuseUnrecoverable

-- Exact: "is" alone takes か and カ, A and Ａ, x² and x2, and the kinds of space as equal. The
-- character codes are compared in slices, since one compare of a whole 330,000-character text takes
-- 16 seconds and slices of this size take about one.
on sameText(x, y)
	considering case, diacriticals, hyphens, punctuation and white space
		if x is not y then return false
	end considering
	set total to count of x
	if total is not (count of y) then return false
	set i to 1
	repeat while i ≤ total
		set j to i + 19999
		if j > total then set j to total
		if (id of (text i thru j of x)) is not (id of (text i thru j of y)) then return false
		set i to j + 1
	end repeat
	return true
end sameText

on listFolders()
	with timeout of 60 seconds
		tell application "Notes"
			set out to {}
			repeat with f in folders
				if not my isTrash(f) then set end of out to {fid:(id of f), fname:(name of f), acct:(my containerName(f)), total:(count of notes of f)}
			end repeat
			return out
		end tell
	end timeout
end listFolders

on describeNote(n)
	tell application "Notes"
		set noteLocked to password protected of n
		set snip to ""
		if not noteLocked then
			set p to plaintext of n
			if (count of p) > 200 then set p to text 1 thru 200 of p
			set snip to p
		end if
		return {nid:(id of n), nname:(name of n), fname:(my containerName(n)), mtime:(modification date of n), islocked:noteLocked, snippet:snip}
	end tell
end describeNote

on findByName(q, folderID, cap)
	with timeout of 120 seconds
		tell application "Notes"
			set trashed to {}
			if folderID is "" then
				set trashed to my trashedIds()
				set hits to notes whose name contains q
			else
				set f to my folderWithId(folderID)
				set hits to notes of f whose name contains q
			end if
			set out to {}
			repeat with n in hits
				if (count of out) ≥ cap then exit repeat
				if trashed does not contain (id of n) then set end of out to my describeNote(n)
			end repeat
			return out
		end tell
	end timeout
end findByName

on findByBody(q, folderID, cap, budget)
	set deadline to (current date) + budget
	with timeout of (budget + 5) seconds
		tell application "Notes"
			set trashed to {}
			if folderID is "" then
				set trashed to my trashedIds()
				set pool to notes
			else
				set f to my folderWithId(folderID)
				set pool to notes of f
			end if
			set out to {}
			set finished to true
			set skipped to 0
			repeat with n in pool
				if (current date) > deadline then
					set finished to false
					exit repeat
				end if
				if (count of out) ≥ cap then exit repeat
				try
					-- A locked note has no text to search, and reading it fails; that is not a skipped note.
					if not (password protected of n) then
						if (plaintext of n) contains q and trashed does not contain (id of n) then set end of out to my describeNote(n)
					end if
				on error
					set skipped to skipped + 1
				end try
			end repeat
			return {complete:finished, hits:out, skipped:skipped}
		end tell
	end timeout
end findByBody

on readNote(nid)
	with timeout of 60 seconds
		tell application "Notes"
			set n to first note whose id is nid
			set noteLocked to password protected of n
			set html to ""
			set names to {}
			if not noteLocked then
				set html to body of n
				repeat with a in attachments of n
					set end of names to (name of a)
				end repeat
			end if
			return {nid:(id of n), nname:(name of n), fname:(my containerName(n)), mtime:(modification date of n), islocked:noteLocked, body:html, files:names}
		end tell
	end timeout
end readNote

on createNote(folderID, html)
	with timeout of 60 seconds
		tell application "Notes"
			set f to my folderWithId(folderID)
			-- A note made in a shared folder would be published to everyone it is shared with.
			my refuseShared(f)
			set n to make new note at f with properties {body:html}
			return {nid:(id of n), nname:(name of n), fname:(my containerName(n))}
		end tell
	end timeout
end createNote

-- Rewrites note nid, whose body the caller read as oldBody. A copy of the old version is first made
-- in the note's folder and moved to Recently Deleted. All of it is one handler so that nothing the
-- caller has not seen is overwritten; an edit that syncs in during it is looked for just before writing.
on changeNote(nid, oldBody, copyBody, newBody)
	with timeout of 60 seconds
		tell application "Notes"
			set n to first note whose id is nid
			my refuseUnrecoverable(id of n)
			-- A change to a shared note shows to everyone at once, and its copy lands in the owner's Recently Deleted.
			set c to container of n
			my refuseShared(n)
			set cur to body of n
			if not my sameText(cur, oldBody) then error "the note changed" number 9014
			if (count of attachments of n) is not 0 then error "the note has attachments" number 9017
			set failNum to 9015
			try
				set k to make new note at c with properties {body:copyBody}
				set kid to id of k
				try
					delete k
				end try
				set isLeft to my trashedIds() does not contain kid
				-- A copy that is not in Recently Deleted must still be somewhere; this fails when it is gone.
				if isLeft then set cur to body of (first note whose id is kid)
				set cur to body of n
				if not my sameText(cur, oldBody) then error "the note changed"
				if (count of attachments of n) is not 0 then error "the note has attachments"
				set failNum to 9016
				set body of n to newBody
				return {nid:(id of n), nname:(name of n), fname:(my containerName(n)), copyleft:isLeft}
			on error
				error "the change did not finish" number failNum
			end try
		end tell
	end timeout
end changeNote

on deleteNote(nid)
	with timeout of 60 seconds
		tell application "Notes"
			set n to first note whose id is nid
			my refuseUnrecoverable(id of n)
			-- A note someone else shared may not come back for the owner from Recently Deleted.
			my refuseShared(n)
			set noteLocked to password protected of n
			set theName to name of n
			set theFolder to ""
			if not noteLocked then set theFolder to my containerName(n)
			delete n
			return {nname:theName, fname:theFolder}
		end tell
	end timeout
end deleteNote

-- Notes cannot answer "name of container of x" in one event (-1728), so the container is fetched first.
on containerName(x)
	tell application "Notes"
		try
			set c to container of x
			return name of c
		end try
	end tell
	return ""
end containerName

on listNotes(folderID)
	with timeout of 60 seconds
		tell application "Notes"
			if folderID is "" then return {ids:(id of notes), mtimes:(modification date of notes), trashed:(my trashedIds())}
			set f to my folderWithId(folderID)
			return {ids:(id of notes of f), mtimes:(modification date of notes of f), trashed:{}}
		end tell
	end timeout
end listNotes

on describeNotes(nids)
	with timeout of 120 seconds
		tell application "Notes"
			set out to {}
			repeat with nid in nids
				try
					set end of out to my describeNote(note id (contents of nid))
				end try
			end repeat
			return out
		end tell
	end timeout
end describeNotes
