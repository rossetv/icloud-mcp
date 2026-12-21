# pdf

A copy of `github.com/ledongthuc/pdf` at `v0.0.0-20261209143936-5d80f2d4399e`, under its BSD licence
(`LICENSE`). It is kept here so that every stream it expands can be bounded, which its API does not allow
from outside.

Every change from upstream is marked `icloud-mcp:` in the code:

- The streams of one document expand to 32 MiB at most, counted over every read. Past that, reading fails.
- Each object stream is expanded once per document, not once for every object looked up in it.
- An xref stream holds at most one entry for every 16 bytes of the file.

`name.go` was run through `gofmt`; nothing else in it changed.
