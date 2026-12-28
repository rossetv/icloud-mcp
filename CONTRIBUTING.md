# Contributing

You need a Mac with Xcode's command line tools, Go as in `go.mod`, [golangci-lint](https://golangci-lint.run) and
[gitleaks](https://github.com/gitleaks/gitleaks).

```
make build                       # bin/icloud-mcp
make bundle                      # in bin/: the server app and Find My's keeper, signed ad hoc, and the sign-in app
packaging/sign-in-app.sh bin     # the sign-in app alone, as bin/find-my-sign-in.tar.gz
make check                       # secret scan, gofmt, go vet, golangci-lint, tests
bash deploy/test/deploy_test.sh  # the install scripts, in a temporary folder, without root
make hooks                       # run make check before every push
```

Find My has checks that CI does not run:

```
ICLOUD_MCP_DOOR=1 go test ./internal/native/door ./cmd/find-my-keeper -v      # adds a throwaway launchd agent
ICLOUD_MCP_MEASURE=1 go test ./cmd/icloud-mcp ./cmd/find-my-keeper -run Measure -v  # what it costs
deploy/test/find-my-attack.sh                                                  # on an installed build; its header says more
```

To look at the page and the sign-in app's windows:

```
ICLOUD_MCP_PAGES=<an existing folder> go test ./internal/page -run TestWriteStates  # each state as an HTML file there
ICLOUD_MCP_WINDOWS=1 go test ./internal/dialogs -run TestShow -v                    # every window, 4 seconds each
```

CI runs the same checks on a pull request, and govulncheck. A release is started by hand from `main` with the Release
workflow.

- **Tests never touch real data**, open a permission prompt or send anything. The few that need your own data run only
  with `ICLOUD_MCP_LIVE=1`: they read your calendar list and contacts, trash a file they made, and ask Apple Maps
  about a public landmark. Never set it in CI.
- **cgo stays in `internal/native/`.**
- **One logical change per commit**, signed, named `type(scope): lower-case description`, such as
  `fix(drive): refuse a path that leaves iCloud Drive`.
- **Nothing personal anywhere**: use `example.com` addresses, `+1 555` numbers and made-up names.
