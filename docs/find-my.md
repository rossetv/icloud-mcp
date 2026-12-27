# Find My

Claude can tell you where your devices, and if you choose your family's, are and were. It is off until you turn it on.

![You sign in on Apple's page in a temporary Chrome window on your laptop. The login is locked there with a key that only the keeper can open, and goes over ssh to the server's Mac. The keeper, a small program under a user of its own, holds the login and the encrypted history. Every 5 minutes it asks Find My where the devices are, every 30 it asks the iPhones for a fresh location. Claude asks the server, the server asks the keeper, and gets places and times, never the login.](images/find-my.svg)

## What you can ask

- "Where is Sam's iPhone?"
- "Where was I on Tuesday afternoon?"
- "When was I last at Central Station?"
- "Tell Sam when I leave the office."

For the last one, Claude does the watching itself by asking again. It watches only while it is running, so a closed chat
sends nothing. The server sends no alerts and keeps no rules.

The server asks nothing extra before a message that follows a location answer: only Claude's own judgment, and any
approval the Claude app asks for, stand in the way ([what that means](../SECURITY.md)).

## Set it up

Once, on the server's Mac, after [installing or updating](../README.md#install):

1. Once a version with Find My is installed, not before, set this in
   `/Library/Application Support/icloud-mcp/config.json`, with `"family": true` for your family's devices too:

   ```json
   "find_my": { "on": true, "family": false }
   ```

2. Run this. It restarts the app and prints the command for step 4:

   ```
   sudo "/Library/Application Support/icloud-mcp/install.sh" --find-my --user "$(id -un)"
   ```

   If you installed with `--label`, pass the same `--label` here, or the app is not restarted.

   Exit status 6 means Find My could not be set up and the app runs as before. Exit status 4 means the app did not come
   up after the restart, as also happens with a wrong or forgotten `--label`.

Once, on your laptop, which must be a Mac with Google Chrome and cosign 3 (`brew install cosign`). The server's Mac
needs Remote Login turned on, for the user the server runs as:

3. Fetch and check the sign-in program. `V` is the version you installed on the server; on an Intel laptop use `amd64`.

   ```
   V=X.Y.Z ARCH=arm64; F=find-my-sign-in-$V-darwin-$ARCH; U=https://github.com/rossetv/icloud-mcp/releases/download/v$V
   curl -fsSLO "$U/$F" && curl -fsSLO "$U/$F.sigstore.json"
   cosign verify-blob --bundle "$F.sigstore.json" --certificate-identity https://github.com/rossetv/icloud-mcp/.github/workflows/release.yml@refs/heads/main --certificate-oidc-issuer https://token.actions.githubusercontent.com "$F" && mv "$F" find-my-sign-in && chmod +x find-my-sign-in
   ```

   Or, with Go: `go install github.com/rossetv/icloud-mcp/cmd/find-my-sign-in@vX.Y.Z`, then run it from
   `$(go env GOPATH)/bin`.

4. Paste the command that step 2 printed, with your server's name for `HOST`, and sign in in the Chrome window:

   ```
   ./find-my-sign-in sam@server.example.com --key <the key it printed>
   ```

When the login has ended, sign in again with `./find-my-sign-in sam@server.example.com`, written as the first time. If
you sign in on the server's Mac itself, do steps 3 and 4 there and leave out `sam@server.example.com`.

Take the sign-in program from the release, never from the server, and copy the key whole: both keep a broken-into server
from getting at your login. An update needs none of this again.

## What is recorded

- Every 5 minutes, where each of your devices is, and your family's with `"family": true`. Without it, Apple is not
  asked for theirs.
- Turning `family` off stops Claude seeing the family's devices and their past; what was recorded stays until you
  [delete it](#delete).
- About every 30 minutes the iPhones are asked for a fresh location.
- The history, your family's too, is kept until you delete it. There is no age setting.
- The login and the history lie in sealed files that belong to a user of their own, not in the Keychain, and are left
  out of Time Machine. [What that protects](../SECURITY.md).
- People you record should know of it.

## How it is doing

```
./find-my-sign-in sam@server.example.com --status
```

| It says | Do |
|---|---|
| Find My: off, though you turned it on | `config.json` cannot be read, or this macOS cannot confine the keeper: its log, below, says which |
| Login: none yet, or ended | sign in |
| Login: paused until a time | wait; it goes on by itself |
| the last try to ask Apple failed, or Apple has not answered since a time | see that the server's Mac is online; if it lasts, sign in again |
| Login: cannot be read | `--remove-login`, then sign in |
| History: damaged, or sealed with another key | delete all history, below |
| History: written by a newer version | update the server |

If the login and history could not be looked at and step 2 fails too, read the log, below. Where it says
`permission denied` for `keys`, the file is good, so do not delete it: put its owner and mode right with
`sudo chown _icloudmcp:_icloudmcp /private/var/db/icloud-mcp-find-my/keys` and
`sudo chmod 600 /private/var/db/icloud-mcp-find-my/keys`. Only where it says `the Find My key file is damaged` is the old
history past reading. Then delete only the key file, with
`sudo rm /private/var/db/icloud-mcp-find-my/keys`, run step 2 again for the new key, then `--remove-login` and sign in
with the command it printed; [delete all history](#delete) to start a new record.

If the keeper does not answer at all, run step 2 again. Read its log with
`sudo cat /Library/Logs/icloud-mcp/find-my.log`.

## Delete

On the server's Mac:

```
K=/Library/PrivilegedHelperTools/io.github.rossetv.icloud-mcp.find-my
sudo "$K" delete-history          # lists the devices recorded, deletes nothing
sudo "$K" delete-history <id>     # one device, with the id from that list
sudo "$K" delete-history --all    # everything
```

This removes it from the file. Backups made by other means, and snapshots, may still hold it. While Find My is on, the
next check starts a new record.

`./find-my-sign-in sam@server.example.com --remove-login` removes the login.

## Turn it off

Set `"on": false` and run step 2 again. Nothing is recorded and Apple is not asked. The login and history stay, and
`--status`, `--remove-login` and `delete-history` still work.

## After a break-in

A stolen login could be renewed into a fuller iCloud session, so:

1. `./find-my-sign-in sam@server.example.com --remove-login`
2. At www.icloud.com, your picture, iCloud Settings: **Sign Out Of All Browsers**.
3. Set a new password for your Apple Account.

## Limits

What it cannot do:

- No AirTags, and nobody outside your family.
- Apple Accounts of mainland China (icloud.com.cn) cannot use it.

Signing in and staying signed in:

- How long a login lasts is not known, perhaps only hours.
- A sign-in that asks for a security key in the temporary window is untested.
- Moving the login from laptop to server is tried only between two Macs on one network.
- After about 8 to 20 minutes without contact the login has to be renewed, at most 6 times in 24 hours; then Find My
  pauses. Signing in again does not reset that count.
- Renewal is proven only 20 minutes after a sign-in: after an outage of about 15 minutes, an older login may need a new
  sign-in. A login refused with no outage gets the same: one renewal, then it ends.
- Apple may send you an email about a renewal, and has locked accounts that used similar tools.

Watching:

- A scheduled task runs hourly at most, and how long one chat can keep checking is not known.
- Whether a text goes out while the server's Mac is locked is not proven.

Locations and history:

- A fresh location can take 90 seconds, longer than one question lasts, so Claude may have to look again.
- That only the named device is woken is not confirmed.
- Times in history are right to within about half an hour, more if a phone did not answer.
- A gap of under 90 minutes in the record with the same place before and after is shown as one stay.
- Visits under about 30 minutes can be missed, and a house number may be a neighbour's.
- About 50 places a minute can be put into words.
- Asking the iPhones for locations uses their battery.
- A replaced phone probably counts as a new device.
- Nothing is recorded while the server's Mac sleeps or is off. After a restart, you can ask again once its user has
  logged in.
- Nothing warns you when recording stops, so days of history can be missed.
- Losing the keeper's key loses the history. Its encryption does not cover a backup that holds both, and earlier backups
  keep what you delete.

How much can be asked:

- A history question covers at most 7 days, and all of them together 400 days of devices in 24 hours.
- A last visit looks within at most 500 m, 30 times in 24 hours.
- A fresh location: once in 2 minutes for a device, 120 times in 24 hours.
- Apple is asked at most 360 times an hour, 300 of them for your questions.
