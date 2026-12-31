# pdf

A copy of `github.com/ledongthuc/pdf` at `v0.0.0-20261209143936-5d80f2d4399e`, under its BSD licence (`LICENSE`). It is
copied because a small PDF can expand to gigabytes in places the original's API cannot limit.

Every change is marked `icloud-mcp:` in the code. Past these limits, reading fails:

| What | Limit |
|---|---|
| Reading all of a document's streams, in and out of every filter, plus 4 KiB per stream opened | 32 MiB |
| Entries in one object or content stream operand | 262,144 |
| Operand stack | 8,192 values, 64 dictionaries |
| Text of one page | 1 MiB |
| Entries in an xref stream | one per 16 bytes of the file |

A compressed stream whose checksum is wrong is still read. Some producers write zeros in its place; after any other
wrong checksum, `Reader.Damaged` says that what was read may be wrong.

`Value.Measure` counts the same way against its own budget. A reader from `NewReaderContext` stops when its context
ends. Object streams and ToUnicode maps are expanded once per document, and a page's streams are opened as they are
reached. `name.go` was only run through `gofmt`.
