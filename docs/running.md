# Keep it running

## Update

Set `V`, `ARCH`, `KEYCHAIN` and `SHA` as in the [install steps](../README.md#install), then:

```
cd /usr/local/src/icloud-mcp
sudo git fetch --tags
sudo git checkout "v$V"
sudo deploy/install.sh --version "$V" --sha256 "$SHA" --identity "iCloud MCP Local" --keychain "$KEYCHAIN" --user "$(id -un)"
```

Your settings stay, and [Find My](find-my.md), if set up, is updated with the app. So is Find My Sign-In on this Mac,
where the installer put it there; a copy you put there yourself is left alone. If the new version does not hold up, the
old one comes back by itself:

![An update checks the release, stops the old app and swaps in the new one. If a step fails, the old app stays or comes back. Exit codes: 0 updated, 1 nothing touched, 5 try again later, 3 rolled back, 4 the service is down.](images/update.svg)

Exit code 2 is a wrong option. A first install that fails has no old app to go back to: it removes what it added and
exits 1, or 4 if it could not.

To go back to a version from before [Find My](find-my.md), first take `find_my` out of `config.json`: that version does
not start with a setting it does not know. The keeper stays installed, and with the setting gone asks Apple nothing.
The same goes for `page_audience` and a version from before [the Find My page](connect.md#the-find-my-page).

## Update with no one at the screen

Put the signing keychain's password in a file and add `--keychain-password-file PATH`. The file must be root's, mode
0600, in a folder only root can write, and hold one line of letters, digits, `+`, `/` or `=`. Anyone with root can
then sign as your local identity, which root could already do.

## Logs

All are in `/Library/Logs/icloud-mcp/`.

| File | Holds |
|---|---|
| `audit.log` | one line per tool call: time, tool, outcome, ids and counts, never content |
| `stderr.log` | starts, stops, refused requests, wrong settings, and a line for each file link made and each try to use one that works: a short fingerprint of the link, its kind, a size and what happened |
| `find-my.log` | with Find My: kinds of events, such as a login that ended |
| `find-my-requests.log` | with Find My: a line for each request to its keeper: time, which way in, kind, outcome and a count; no device, no place |

With `heic_helper` set, it also says at each start whether the photo helper works.

Every Sunday at 03:17 a job starts a new `audit.log` and `find-my-requests.log` and keeps the old ones, and empties
`stderr.log` and `find-my.log` if over 10 MiB. Audit and request logs can only be added to. To delete an old one:

```
sudo chflags nosappnd /Library/Logs/icloud-mcp/audit-<time>.log
sudo rm /Library/Logs/icloud-mcp/audit-<time>.log
```

An old `find-my-requests-<time>.log` goes the same way.

## Uninstall

```
cd /usr/local/src/icloud-mcp
sudo deploy/uninstall.sh --user "$(id -un)"
```

This keeps your settings, logs and signing identity. Add `--purge` to remove the settings and logs, and
`--remove-identity --identity "iCloud MCP Local" --keychain /Library/Keychains/icloud-mcp-signing.keychain-db` to
remove the identity.

Find My Sign-In is removed from `/Applications`, if the installer put it there; on a laptop, move it to the Trash.
The Find My program is removed. Its login and history stay unless you add `--purge`, which removes them, their key and
the user `_icloudmcp`; [backups and snapshots may still hold them](find-my.md#delete).

With any of these, macOS keeps the sandbox's folders in `~/Library/Containers`: `io.github.rossetv.icloud-mcp`, and
`io.github.rossetv.icloud-mcp.photo` if the photo helper ran. The permissions you gave in System Settings, the checkout
and a keychain password file also stay.

## Forks

Pass `--label` (your launchd label) and `--repo` (your `OWNER/REPO`) to the installer, and change the bundle id in
`packaging/Info.plist`. The photo helper's id, in `packaging/photo-helper/Info.plist`, must be that id followed by
`.photo`.

Find My's names stay as they are, whatever the label: its program, its service and its user. Pass `--label` to
`--find-my` too, and change `repo` at the top of `deploy/set-up-find-my.sh`, and the address in the line of
[the guide](find-my.md#set-up-the-app-on-your-laptop), to yours: the app then comes from your release and is checked
against your repository's name.
