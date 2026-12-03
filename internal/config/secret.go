package config

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// Secret is a credential. It redacts itself when printed, logged or marshalled.
// Use Reveal to obtain the value at the point of use.
type Secret struct{ v string }

// NewSecret wraps a value.
func NewSecret(v string) Secret { return Secret{v: v} }

// Reveal returns the secret value.
func (s Secret) Reveal() string { return s.v }

// Empty reports whether the secret is unset.
func (s Secret) Empty() bool { return s.v == "" }

const redacted = "[redacted]"

func (s Secret) String() string {
	if s.v == "" {
		return ""
	}
	return redacted
}

// GoString implements fmt.GoStringer so %#v doesn't leak either.
func (s Secret) GoString() string { return s.String() }

// Format implements fmt.Formatter so every verb is redacted.
func (s Secret) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(s.String())) }

// LogValue implements slog.LogValuer.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// MarshalJSON implements json.Marshaler.
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + s.String() + `"`), nil }

// MarshalYAML implements yaml.Marshaler.
func (s Secret) MarshalYAML() (any, error) { return s.String(), nil }

// secretSpec ties each secret to its environment variable name.
var secretSpecs = []struct {
	env string
	set func(*Secrets, Secret)
}{
	{"KITH_MATRIX_PASSWORD", func(s *Secrets, v Secret) { s.MatrixPassword = v }},
	{"KITH_MATRIX_ACCESS_TOKEN", func(s *Secrets, v Secret) { s.MatrixAccessToken = v }},
	{"KITH_PICKLE_KEY", func(s *Secrets, v Secret) { s.PickleKey = v }},
	{"KITH_RECOVERY_KEY", func(s *Secrets, v Secret) { s.RecoveryKey = v }},
	{"ANTHROPIC_API_KEY", func(s *Secrets, v Secret) { s.AnthropicAPIKey = v }},
	{"KITH_OPENAI_API_KEY", func(s *Secrets, v Secret) { s.OpenAIAPIKey = v }},
	{"KITH_POSTGRES_DSN", func(s *Secrets, v Secret) { s.PostgresDSN = v }},
	{"KITH_PII_TOKEN", func(s *Secrets, v Secret) { s.PIIToken = v }},
}

// SecretEnvNames lists the environment variables that carry secrets.
func SecretEnvNames() []string {
	out := make([]string, 0, len(secretSpecs))
	for _, s := range secretSpecs {
		out = append(out, s.env)
	}
	return out
}

// loadSecrets reads NAME, or the file named by NAME_FILE. Setting both is an error.
func loadSecrets(lookup func(string) (string, bool)) (Secrets, error) {
	var out Secrets
	for _, spec := range secretSpecs {
		direct, hasDirect := lookup(spec.env)
		file, hasFile := lookup(spec.env + "_FILE")
		if hasDirect && direct != "" && hasFile && file != "" {
			return out, fmt.Errorf("both %s and %s_FILE are set; use one", spec.env, spec.env)
		}
		var val string
		switch {
		case hasFile && file != "":
			raw, err := os.ReadFile(file) //nolint:gosec // operator-provided secret path
			if err != nil {
				return out, fmt.Errorf("read %s_FILE: %w", spec.env, err)
			}
			val = strings.TrimSpace(string(raw))
		case hasDirect:
			val = strings.TrimSpace(direct)
		}
		spec.set(&out, NewSecret(val))
	}
	return out, nil
}
