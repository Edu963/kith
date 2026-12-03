package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "kith.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const minimalYAML = `
matrix:
  homeserver: http://localhost:8008
  user_id: "@kith:localhost"
`

var minimalEnv = map[string]string{
	"KITH_MATRIX_PASSWORD": "hunter2",
	"KITH_PICKLE_KEY":      "pickle",
}

func TestLoadMinimal(t *testing.T) {
	cfg, err := load(writeFile(t, minimalYAML), env(minimalEnv))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Anthropic.Model != "claude-sonnet-5-5" {
		t.Errorf("default model = %q", cfg.Anthropic.Model)
	}
	if cfg.Storage.SQLitePath != filepath.Join("data", "kith.db") {
		t.Errorf("derived sqlite path = %q", cfg.Storage.SQLitePath)
	}
	if cfg.Secrets.MatrixPassword.Reveal() != "hunter2" {
		t.Errorf("password not loaded")
	}
	if cfg.ServerName() != "localhost" {
		t.Errorf("server name = %q", cfg.ServerName())
	}
}

func TestEnvOverrides(t *testing.T) {
	e := map[string]string{
		"KITH_MATRIX_HOMESERVER":          "https://matrix.example.org",
		"KITH_MATRIX_E2EE_ENABLED":        "false",
		"KITH_AGENT_MAX_TURNS":            "3",
		"KITH_AGENT_STREAM_EDIT_INTERVAL": "250ms",
		"KITH_BUDGET_GLOBAL_DAILY_USD":    "12.5",
		"KITH_ADMINS":                     "@a:x, @b:y",
	}
	for k, v := range minimalEnv {
		e[k] = v
	}
	cfg, err := load(writeFile(t, minimalYAML), env(e))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Matrix.Homeserver != "https://matrix.example.org" || cfg.Matrix.E2EE.Enabled {
		t.Errorf("matrix overrides not applied: %+v", cfg.Matrix)
	}
	if cfg.Agent.MaxTurns != 3 || cfg.Agent.StreamEditInterval != 250*time.Millisecond {
		t.Errorf("agent overrides not applied: %+v", cfg.Agent)
	}
	if cfg.Budget.Global.DailyUSD != 12.5 {
		t.Errorf("budget override = %v", cfg.Budget.Global.DailyUSD)
	}
	if len(cfg.Admins) != 2 || cfg.Admins[1] != "@b:y" || !cfg.IsAdmin("@a:x") {
		t.Errorf("admins = %v", cfg.Admins)
	}
}

func TestBadEnvValue(t *testing.T) {
	e := map[string]string{"KITH_AGENT_MAX_TURNS": "many"}
	for k, v := range minimalEnv {
		e[k] = v
	}
	if _, err := load(writeFile(t, minimalYAML), env(e)); err == nil || !strings.Contains(err.Error(), "KITH_AGENT_MAX_TURNS") {
		t.Fatalf("expected env error, got %v", err)
	}
}

func TestSecretFromFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(p, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := load(writeFile(t, minimalYAML), env(map[string]string{
		"KITH_MATRIX_PASSWORD_FILE": p,
		"KITH_PICKLE_KEY":           "x",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Secrets.MatrixPassword.Reveal() != "from-file" {
		t.Fatalf("got %q", cfg.Secrets.MatrixPassword.Reveal())
	}
}

func TestSecretBothSourcesRejected(t *testing.T) {
	_, err := load(writeFile(t, minimalYAML), env(map[string]string{
		"KITH_MATRIX_PASSWORD":      "a",
		"KITH_MATRIX_PASSWORD_FILE": "/nonexistent",
	}))
	if err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("expected both-set error, got %v", err)
	}
}

func TestSecretsNeverInYAML(t *testing.T) {
	// A password in YAML is an unknown field and must be rejected.
	_, err := load(writeFile(t, minimalYAML+"  password: oops\n"), env(minimalEnv))
	if err == nil {
		t.Fatal("expected unknown-field error for inline secret")
	}
}

func TestSecretRedaction(t *testing.T) {
	s := NewSecret("sk-ant-supersecret")
	for _, out := range []string{
		fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %q", s, s, s, s, s),
		fmt.Sprintf("%v", Secrets{AnthropicAPIKey: s}),
	} {
		if strings.Contains(out, "supersecret") {
			t.Fatalf("secret leaked in %q", out)
		}
	}
	b, _ := json.Marshal(struct{ K Secret }{s})
	if strings.Contains(string(b), "supersecret") {
		t.Fatalf("secret leaked in json %s", b)
	}
	var sb strings.Builder
	slog.New(slog.NewJSONHandler(&sb, nil)).Info("x", "key", s)
	if strings.Contains(sb.String(), "supersecret") {
		t.Fatalf("secret leaked in slog %s", sb.String())
	}
}

func TestValidationErrors(t *testing.T) {
	cases := map[string]struct {
		yaml string
		env  map[string]string
		want string
	}{
		"no homeserver":              {"matrix: {user_id: '@k:x'}", minimalEnv, "matrix.homeserver"},
		"bad user id":                {"matrix: {homeserver: 'http://h', user_id: 'kith'}", minimalEnv, "matrix.user_id"},
		"no credentials":             {minimalYAML, map[string]string{"KITH_PICKLE_KEY": "p"}, "KITH_MATRIX_PASSWORD"},
		"no pickle key":              {minimalYAML, map[string]string{"KITH_MATRIX_PASSWORD": "p"}, "KITH_PICKLE_KEY"},
		"postgres needs dsn":         {minimalYAML + "storage: {driver: postgres}\n", minimalEnv, "KITH_POSTGRES_DSN"},
		"bad tool server":            {minimalYAML + "tools:\n  servers:\n    - {name: gh, transport: stdio}\n", minimalEnv, "command is required"},
		"bad tool class":             {minimalYAML + "tools:\n  servers:\n    - {name: gh, transport: http, url: 'http://x', classes: {a: maybe}}\n", minimalEnv, "must be read or write"},
		"pii http needs url":         {minimalYAML + "pii: {provider: http}\n", minimalEnv, "pii.http.url"},
		"list policy needs inviters": {minimalYAML + "  invite_policy: list\n", minimalEnv, "allowed_inviters"},
		"unknown provider":           {minimalYAML + "provider: bedrock\n", minimalEnv, "provider must be"},
		"openai needs base_url":      {minimalYAML + "provider: openai\nopenai: {model: llama3.1}\n", minimalEnv, "openai.base_url"},
		"openai needs model":         {minimalYAML + "provider: openai\nopenai: {base_url: 'http://localhost:11434/v1'}\n", minimalEnv, "openai.model"},
		"openai structured output":   {minimalYAML + "provider: openai\nopenai: {base_url: 'http://h/v1', model: m, structured_output: xml}\n", minimalEnv, "structured_output"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := load(writeFile(t, tc.yaml), env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestExampleConfigLoads(t *testing.T) {
	for _, p := range []string{"../../examples/kith.yaml", "../../dev/kith.dev.yaml"} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("%s not present yet", p)
		}
		if _, err := load(p, env(minimalEnv)); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestEnvNamesCoverNestedFields(t *testing.T) {
	names := strings.Join(EnvNames(), " ")
	for _, want := range []string{"KITH_MATRIX_E2EE_ENABLED", "KITH_ANTHROPIC_MODEL", "KITH_PII_HTTP_URL", "KITH_ADMINS"} {
		if !strings.Contains(names, want) {
			t.Errorf("EnvNames missing %s", want)
		}
	}
}

func TestOpenAIProvider(t *testing.T) {
	y := minimalYAML + `
provider: openai
openai:
  base_url: http://localhost:11434/v1
  model: llama3.1:8b
  allowed_models: [qwen2.5:32b, llama3.1:8b]
  pricing:
    qwen2.5:32b: {input_per_mtok: 0.1, output_per_mtok: 0.2}
`
	e := map[string]string{"KITH_OPENAI_API_KEY": "local-secret", "KITH_OPENAI_MAX_TOKENS": "2048"}
	for k, v := range minimalEnv {
		e[k] = v
	}
	cfg, err := load(writeFile(t, y), env(e))
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.LLM()
	if s.Provider != ProviderOpenAI || s.Model != "llama3.1:8b" || s.CheapModel != "llama3.1:8b" || s.MaxTokens != 2048 || s.Effort != "" {
		t.Fatalf("settings = %+v", s)
	}
	if cfg.Secrets.OpenAIAPIKey.Reveal() != "local-secret" || cfg.OpenAI.StructuredOutput != "json_schema" || !cfg.OpenAI.StripThinking {
		t.Fatalf("openai = %+v", cfg.OpenAI)
	}
	if got := cfg.RoomModelChoices(); strings.Join(got, ",") != "llama3.1:8b,qwen2.5:32b" {
		t.Fatalf("choices = %v", got)
	}
	if !cfg.RoomModelAllowed("qwen2.5:32b") || cfg.RoomModelAllowed("claude-sonnet-5-5") || cfg.RoomModelAllowed("mistral") {
		t.Fatal("room model allowlist not enforced")
	}

	// The Anthropic provider accepts any Claude model ID and nothing else.
	d := Defaults()
	if d.LLM().Provider != ProviderAnthropic || d.LLM().Model != "claude-sonnet-5-5" || !d.RoomModelAllowed("claude-opus-5-5") || d.RoomModelAllowed("llama3.1") {
		t.Fatalf("anthropic defaults: %+v", d.LLM())
	}
}
