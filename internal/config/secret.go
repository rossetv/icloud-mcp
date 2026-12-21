package config

import "log/slog"

// Secret is a credential read from a file. Every way of printing it shows a
// placeholder; only Reveal gives the value.
type Secret struct{ value string }

// NewSecret wraps a value; the loader is the only production source of one.
func NewSecret(v string) Secret { return Secret{v} }

const redacted = "[redacted]"

// Reveal returns the secret itself, for comparing or sending, never for logs.
func (s Secret) Reveal() string { return s.value }

// IsSet reports whether a value was loaded.
func (s Secret) IsSet() bool { return s.value != "" }

func (Secret) String() string               { return redacted }
func (Secret) GoString() string             { return redacted }
func (Secret) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Secret) MarshalText() ([]byte, error) { return []byte(redacted), nil }
