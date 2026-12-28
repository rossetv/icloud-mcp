.PHONY: check secrets test build bundle hooks

# Everything the CI jobs run: secrets, formatting, vet, lint and tests.
check: secrets
	@test -z "$$(gofmt -l .)" || { echo "run gofmt on:"; gofmt -l .; exit 1; }
	go vet ./...
	golangci-lint run ./...
	go test -p 4 ./...

secrets:
	scripts/hooks/scan

test:
	go test -p 4 ./...

# cgo is needed for the Apple frameworks, so this builds on a Mac.
build:
	CGO_ENABLED=1 go build -trimpath -ldflags "-X main.version=$$(git describe --tags --always --dirty 2>/dev/null || echo dev)" -o bin/icloud-mcp ./cmd/icloud-mcp

# The app bundle for this Mac and the sign-in app, signed ad hoc for a local run.
bundle:
	packaging/bundle.sh "$$(go env GOARCH)" bin --adhoc
	packaging/sign-in-app.sh bin

# Installs the pre-push hook in this clone, unless a hook of that name is already there.
hooks:
	@hook="$$(git rev-parse --git-path hooks/pre-push)"; \
	if [ -e "$$hook" ] || [ -L "$$hook" ]; then \
		echo "$$hook exists; call $(CURDIR)/scripts/hooks/pre-push from it"; exit 1; \
	fi; \
	mkdir -p "$$(dirname "$$hook")" && ln -s "$(CURDIR)/scripts/hooks/pre-push" "$$hook" && echo "installed $$hook"
