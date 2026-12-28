# Find My

Claude can tell you where your devices, and if you choose your family's, are and were. It is off until you turn it on.

![Once, you get Find My Sign-In from the project's release on GitHub; it is checked on your laptop, and the server gives only a short code. The page shows how Find My is and its button opens the app, which asks first; then you sign in to Apple in a temporary Chrome window. The login is locked on the laptop and goes over ssh to the server's Mac: the page and Cloudflare never see your password or login. The keeper holds the login and the encrypted history and asks Find My where the devices are. Claude gets places and times, never the login.](images/find-my.svg)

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

2. Run this. It restarts the app and ends with a short code for your laptop:

   ```
   sudo "/Library/Application Support/icloud-mcp/install.sh" --find-my --user "$(id -un)"
   ```

   If you installed with `--label`, pass the same `--label` here, or it stops before changing anything.

   Exit status 6 means Find My could not be set up and the app runs as before. Exit status 4 means the app did not come
   up after the restart.

## Sign in

You sign in with **Find My Sign-In**, a small Mac app. It needs Google Chrome on the Mac it runs on.

**On your laptop, which is recommended.** Your Apple password is then never typed on the machine that is on all the
time and could be broken into. Turn on Remote Login on the server's Mac, for the user the server runs as, then
[set up the app](#set-up-the-app-on-your-laptop). The laptop has to reach the server directly: at home or on your VPN.

**Or on the server's Mac.** Add `--sign-in-here` to step 2, which puts the app in `/Applications`; there is nothing else
to set up:

```
sudo "/Library/Application Support/icloud-mcp/install.sh" --find-my --sign-in-here --user "$(id -un)"
```

It works there for the user the server runs as. Updates renew that app. An app you put there yourself is left alone,
and the option asks you to move it to the Trash first.

## An ssh key for the app

The app gets into the server with an ssh key, one that asks nothing. If you have none, make one on your laptop and put
it on the server, with your user and the server's name:

```
ssh-keygen -t ed25519                                 # keep the place it offers; choose a passphrase
/usr/bin/ssh-add --apple-use-keychain ~/.ssh/id_ed25519
ssh-copy-id sam@server.example.com                    # asks for your password on the server, this once
```

So that the passphrase is still known after a restart, add these lines to `~/.ssh/config`:

```
Host *
  IgnoreUnknown UseKeychain
  UseKeychain yes
  AddKeysToAgent yes
```

The app uses Homebrew's ssh where you have it, which cannot read the Keychain: run the `ssh-add` line again after a
restart.

## Set up the app on your laptop

Paste this line into Terminal:

```
/bin/bash -c "$(curl -fsSL --proto '=https' https://raw.githubusercontent.com/rossetv/icloud-mcp/main/deploy/set-up-find-my.sh)"
```

Take it only from this page on GitHub: never from the server, a chat or a mail. When it asks, paste the code that
step 2 printed, such as `1.2.3/<43 characters>/sam@server.example.com`: the version, the server's key, your user there
and its name.

It downloads Find My Sign-In from this project's release on GitHub, checks its signature with cosign (yours, or one it
downloads for the occasion), puts it in Applications and opens it. ssh may first ask you about the server.

- The name step 2 prints works at home. For your VPN, change it at the end of the code, or run step 2 with
  `--host NAME`. The new name takes the old one's place in the app.
- For a newer version, use the same line with the new code, or with the old code and the new version in front.
- If it says that another key is kept for the server, press Return unless you set Find My up again yourself:
  [Another key](#another-key).
- If it says that this adds a new server, type yes only if you meant to have one more. If you only wanted to renew the
  app, press Return and look at your server: it may have been [broken into](#after-a-break-in).

To check the app by hand instead, with cosign 3 (`brew install cosign`), where `V` is the server's version and `HOST`
and `KEY` are the last two parts of the code. Look at the code before you type any of it into a command: it holds only
letters, digits and `. _ : @ - /`, and if you see anything else, stop.

```
V='X.Y.Z'; F=find-my-sign-in-$V.tar.gz; U=https://github.com/rossetv/icloud-mcp/releases/download/v$V
cd "$(mktemp -d)" && curl -fsSLO "$U/$F" && curl -fsSLO "$U/$F.sigstore.json" &&
  cosign verify-blob --bundle "$F.sigstore.json" --certificate-identity https://github.com/rossetv/icloud-mcp/.github/workflows/release.yml@refs/heads/main --certificate-oidc-issuer https://token.actions.githubusercontent.com "$F" &&
  tar -xzf "$F" && "Find My Sign-In.app/Contents/MacOS/find-my-sign-in" 'HOST' --key 'KEY' --set-up
```

## Use the app

Open **Find My Sign-In** from Applications, or press the button on the page. It names the server and asks first: **Sign
in**, or **Remove login**. Type your Apple password only in the Chrome window on www.icloud.com. Tick "Keep me signed
in" and choose Trust if the page offers them; Chrome closes by itself.

The temporary Chrome profile of a sign-in may hold your whole iCloud session. If it cannot be deleted, it stays in your
temporary folder, `$TMPDIR`, as `icloud-mcp-find-my-…`, and the next sign-in tries again. If it is still there then,
delete it by hand.

The page at your server's address shows whether Find My works. It is optional: the app works without it, and
[Connect Claude](connect.md#the-find-my-page) says how to turn it on.

The page does not check the history, so it can say Working while the history cannot be read, which `--status`
[shows](#history-and-keys). After one failed try to reach Apple, Claude and `--status` may already say that Apple did
not answer while the page still says Working, for up to an hour.

- The app cannot answer ssh's questions. With a password, a key whose passphrase is not in the ssh agent, or a security
  key with a PIN, sign in [in Terminal](#in-terminal) instead.
- Escape does nothing in the app's questions; Enter and Cancel cancel.
- With several servers, the list may need a click before it takes keys.
- On macOS 15 and later, macOS may ask to let the app find devices on your local network: allow it, or the app cannot
  reach a server at home.
- If your ssh keys are in Documents, macOS may ask to let the app read them, and may ask again after a newer app.

## In Terminal

The program inside the app does the same from Terminal, where ssh can ask what it needs:

```
F="/Applications/Find My Sign-In.app/Contents/MacOS/find-my-sign-in"
"$F" sam@server.example.com                  # sign in
"$F" sam@server.example.com --status         # how it is doing
"$F" sam@server.example.com --remove-login   # remove the login
```

If the app is in your own Applications folder, begin `F` with `$HOME/Applications`. On the server's Mac, leave out
`sam@server.example.com`. If no key is kept for the server yet, sign in with `--key` and the key in the code that
step 2 printed, copied whole. Never copy the app or the program from the server to your laptop.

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

## When it does not work

| The page or the app says | Do |
|---|---|
| Turned off | [turn it on](#set-it-up). If you did, `config.json` cannot be read, or this macOS cannot confine the keeper: the keeper's log, below, says which |
| Find My is off on the server | [turn it on](#set-it-up) |
| Can't tell | run step 2 again, and read the keeper's log |
| Login can't be read | sign in again; that replaces it |
| Paused (`--status` and Claude say so too) | nothing to do: it goes on by itself at the time named |
| Apple is not answering (`--status` and Claude say so too) | it goes on by itself. See that the server's Mac is online; if it lasts, sign in again |
| The Find My keeper does not answer | run step 2 again on the server's Mac |
| The server can't be reached | see that the server's Mac is on, and that your Mac is at home or on your VPN. At home, allow Find My Sign-In under System Settings, Privacy & Security, Local Network, then try again |
| ssh needs an answer from you first | run `ssh sam@server.example.com` once and answer. If ssh warns that the host's key has changed, treat it as [another key](#another-key). If ssh says `Too many authentication failures`, name the one key for the server in `~/.ssh/config`: under `Host server.example.com`, `IdentityFile` with its path and `IdentitiesOnly yes`. If it comes back every time, give the app [an ssh key](#an-ssh-key-for-the-app), or sign in [in Terminal](#in-terminal) |
| In Terminal: the server answered, but did not let your ssh key in | see [An ssh key for the app](#an-ssh-key-for-the-app); if ssh says `Too many authentication failures`, name the one key, as in the row above |
| This server's key is not the one you set up | [Another key](#another-key) |
| Cancelled, but it may have gone through | look at the page; where the server has none, run `--status` [in Terminal](#in-terminal) |
| It did not work | run the program [in Terminal](#in-terminal) with `--status`; if that looks right, sign in there, and it says why |
| This Mac is not set up yet | [set up the app](#set-up-the-app-on-your-laptop); on the server's Mac, [run step 2 with `--sign-in-here`](#sign-in) |

The keeper's log, on the server's Mac: `sudo cat /Library/Logs/icloud-mcp/find-my.log`.

### Another key

First ask: did you set Find My up again on the server's Mac yourself, by deleting its key file or its data?

If you did not, treat the server as broken into. Sign in nowhere, and take nothing it shows, prints or sends for true,
no code or command either. Follow [After a break-in](#after-a-break-in) from another device.

Only once you know why the key changed, or have set that Mac up anew, [set up the app](#set-up-the-app-on-your-laptop)
again.

### History and keys

`--status` also says when the history cannot be read:

| It says | Do |
|---|---|
| History: damaged, or sealed with another key | [delete all history](#delete) |
| History: written by a newer version | update the server |

If it says the login and history could not be looked at and step 2 fails too, read the keeper's log. Where it says
`permission denied` for `keys`, the file is good, so do not delete it: put its owner and mode right with
`sudo chown _icloudmcp:_icloudmcp /private/var/db/icloud-mcp-find-my/keys` and
`sudo chmod 600 /private/var/db/icloud-mcp-find-my/keys`. Only where it says `the Find My key file is damaged` is
the old history past reading. Then delete only the key file, with
`sudo rm /private/var/db/icloud-mcp-find-my/keys`, and run step 2 again for a new key.
[Set up the app](#set-up-the-app-on-your-laptop) again with it, sign in, and [delete all history](#delete) to start a
new record.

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

**Remove login** in the app removes the login, as does `--remove-login` [in Terminal](#in-terminal).

## Turn it off

Set `"on": false` and run step 2 again. Nothing is recorded and Apple is not asked. The login and history stay, and
`--status`, removing the login and `delete-history` still work.

## After a break-in

A stolen login could be renewed into a fuller iCloud session, so:

1. Remove the login: **Remove login** in the app.
2. At www.icloud.com, your picture, iCloud Settings: **Sign Out Of All Browsers**.
3. Set a new password for your Apple Account.

## Limits

What it cannot do:

- No AirTags, and nobody outside your family.
- No signing in from a phone: the page only shows the status there.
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
