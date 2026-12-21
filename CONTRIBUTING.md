# Contributing

You need a Mac with Xcode's command line tools (the Apple frameworks are called through cgo, which is allowed
only under `internal/native/`), Go as in `go.mod`, [golangci-lint](https://golangci-lint.run) and
[gitleaks](https://github.com/gitleaks/gitleaks).

## Build and run

```
make build     # bin/icloud-mcp
make bundle    # bin/iCloud MCP.app for this Mac, signed ad hoc
```

## Check your change

```
go test -p 2 ./...
golangci-lint run ./...
bash deploy/test/deploy_test.sh
make check
```

`make check` is what CI runs: the secret scan, gofmt, `go vet`, golangci-lint and the tests. The deploy test
runs the install and uninstall scripts for real against a temporary folder, with no root, network or keychain.
`make hooks` installs a pre-push hook that runs `make check` and the secret scan.

Tests never open a macOS permission prompt, read your real Mail, Messages, Notes, Calendars or Contacts, or
send anything. The few that do need real data are skipped unless `ICLOUD_MCP_LIVE=1`; they read the owner's
calendar list and contacts, and move a file they made to the Trash. Run them only on your own Mac, never on someone
else's account, and never in CI.

## Commits

- Conventional Commits: `type(scope): imperative lower-case description`, such as
  `fix(drive): refuse a path that leaves iCloud Drive`. One logical change per commit.
- Sign every commit.
- Nothing personal in code, tests, fixtures, comments or commit messages: use `example.com` addresses,
  `+1 555` numbers and made-up names. The secret scan looks for secrets, IBANs and email addresses.
