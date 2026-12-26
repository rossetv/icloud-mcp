# Keep it running

## Update

Set `V`, `ARCH`, `KEYCHAIN` and `SHA` as in the [install steps](../README.md#install), then:

```
cd /usr/local/src/icloud-mcp
sudo git fetch --tags
sudo git checkout "v$V"
sudo deploy/install.sh --version "$V" --sha256 "$SHA" --identity "iCloud MCP Local" --keychain "$KEYCHAIN" --user "$(id -un)"
```

Your settings stay. If the new version does not hold up, the old one comes back by itself:

![An update checks the release, stops the old app and swaps in the new one. If a step fails, the old app stays or comes back. Exit codes: 0 updated, 1 nothing touched, 5 try again later, 3 rolled back, 4 the service is down.](images/update.svg)

Exit code 2 is a wrong option. A first install that fails has no old app to go back to: it removes what it added and
exits 1, or 4 if it could not.

## Update with no one at the screen

Put the signing keychain's password in a file and add `--keychain-password-file PATH`. The file must be root's, mode
0600, in a folder only root can write, and hold one line of letters, digits, `+`, `/` or `=`. Anyone with root can
then sign as your local identity, which root could already do.

## Logs

Both are in `/Library/Logs/icloud-mcp/`.

| File | Holds |
|---|---|
| `audit.log` | one line per tool call: time, tool, outcome, ids and counts, never content |
| `stderr.log` | starts, stops, refused requests, wrong settings, and a line for each file link made and each try to use one that works: a short fingerprint of the link, its kind, a size and what happened |

With `heic_helper` set, it also says at each start whether the photo helper works.

Every Sunday at 03:17 a job starts a new `audit.log` and keeps the old one, and empties `stderr.log` if it is over
10 MiB. Audit logs can only be added to. To delete an old one:

```
sudo chflags nosappnd /Library/Logs/icloud-mcp/audit-<time>.log
sudo rm /Library/Logs/icloud-mcp/audit-<time>.log
```

## Uninstall

```
cd /usr/local/src/icloud-mcp
sudo deploy/uninstall.sh --user "$(id -un)"
```

This keeps your settings, logs and signing identity. Add `--purge` to remove the settings and logs, and
`--remove-identity --identity "iCloud MCP Local" --keychain /Library/Keychains/icloud-mcp-signing.keychain-db` to
remove the identity.

With any of these, macOS keeps the sandbox's folders in `~/Library/Containers`: `io.github.rossetv.icloud-mcp`, and
`io.github.rossetv.icloud-mcp.photo` if the photo helper ran. The permissions you gave in System Settings, the checkout
and a keychain password file also stay.

## Forks

Pass `--label` (your launchd label) and `--repo` (your `OWNER/REPO`) to the installer, and change the bundle id in
`packaging/Info.plist`. The photo helper's id, in `packaging/photo-helper/Info.plist`, must be that id followed by
`.photo`.
