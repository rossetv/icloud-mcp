# pdf

A copy of `github.com/ledongthuc/pdf` at `v0.0.0-20261209143936-5d80f2d4399e`, under its BSD licence
(`LICENSE`). It is kept here so that every stream it expands can be bounded, which its API does not allow
from outside.

Every change from upstream is marked `icloud-mcp:` in the code:

- Reading one document's streams costs 32 MiB at most, counted over every read: the bytes each filter takes in
  and gives out, and 4 KiB for each stream opened. Past that, reading fails. `Value.Measure` counts a stream the
  same way against a budget of its own.
- A reader opened with `NewReaderContext` stops reading once its context ends.
- Each object stream is expanded, and each font's ToUnicode map read, once per document.
- The streams a page's contents name are opened one at a time, as they are reached.
- An object, or one content stream operand, holds at most 262,144 array and dictionary entries. The operand stack
  holds 8,192 values and 64 dictionaries, and a page's text stops at 1 MiB; past these, the page fails.
- An xref stream holds at most one entry for every 16 bytes of the file.

`name.go` was run through `gofmt`; nothing else in it changed.
