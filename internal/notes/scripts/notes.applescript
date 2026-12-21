on listFolders()
	with timeout of 60 seconds
		tell application "Notes"
			set out to {}
			repeat with f in folders
				set end of out to {fid:(id of f), fname:(name of f), acct:(my containerName(f)), total:(count of notes of f)}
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
			if folderID is "" then
				set hits to notes whose name contains q
			else
				set hits to notes of (first folder whose id is folderID) whose name contains q
			end if
			set out to {}
			repeat with n in hits
				if (count of out) ≥ cap then exit repeat
				set end of out to my describeNote(n)
			end repeat
			return out
		end tell
	end timeout
end findByName

on findByBody(q, folderID, cap, budget)
	set deadline to (current date) + budget
	with timeout of (budget + 5) seconds
		tell application "Notes"
			if folderID is "" then
				set pool to notes
			else
				set pool to notes of (first folder whose id is folderID)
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
					if (plaintext of n) contains q then set end of out to my describeNote(n)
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
			set n to make new note at (first folder whose id is folderID) with properties {body:html}
			return {nid:(id of n), nname:(name of n), fname:(my containerName(n))}
		end tell
	end timeout
end createNote

on updateNote(nid, html)
	with timeout of 60 seconds
		tell application "Notes"
			set n to first note whose id is nid
			set body of n to html
			return {nid:(id of n), nname:(name of n), fname:(my containerName(n))}
		end tell
	end timeout
end updateNote

-- A new note in the same folder as note nid, for keeping its old version.
on copyNote(nid, html)
	with timeout of 60 seconds
		tell application "Notes"
			set n to first note whose id is nid
			set c to container of n
			set k to make new note at c with properties {body:html}
			return {nid:(id of k), nname:(name of k), fname:(my containerName(k))}
		end tell
	end timeout
end copyNote

on deleteNote(nid)
	with timeout of 60 seconds
		tell application "Notes"
			set n to first note whose id is nid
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
			if folderID is "" then return {ids:(id of notes), mtimes:(modification date of notes)}
			set f to first folder whose id is folderID
			return {ids:(id of notes of f), mtimes:(modification date of notes of f)}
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
