// Package config loads kith's configuration from a YAML file, applies KITH_*
// environment overrides, and reads secrets from the environment or from files.
//
// Secrets are never read from the YAML file. They are held as Secret values,
// which redact themselves when formatted, logged or marshalled.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the full kith configuration.
type Config struct {
	Log     Log      `yaml:"log"`
	DataDir string   `yaml:"data_dir"`
	Admins  []string `yaml:"admins"`
	HTTP    HTTP     `yaml:"http"`
	Matrix  Matrix   `yaml:"matrix"`
	Storage Storage  `yaml:"storage"`
	// Provider selects the model backend: "anthropic" (default) or "openai"
	// (any OpenAI-compatible server: Ollama, vLLM, LM Studio, llama.cpp,
	// LocalAI, LiteLLM, company gateways).
	Provider    string      `yaml:"provider"`
	Anthropic   Anthropic   `yaml:"anthropic"`
	OpenAI      OpenAI      `yaml:"openai"`
	Agent       Agent       `yaml:"agent"`
	Permissions Permissions `yaml:"permissions"`
	Tools       Tools       `yaml:"tools"`
	Budget      Budget      `yaml:"budget"`
	Audit       Audit       `yaml:"audit"`
	Ambient     Ambient     `yaml:"ambient"`
	Scheduler   Scheduler   `yaml:"scheduler"`
	PII         PII         `yaml:"pii"`

	// Secrets are populated from the environment only.
	Secrets Secrets `yaml:"-"`
}

// Log configures structured logging.
type Log struct {
	Level  string `yaml:"level"`  // debug, info, warn, error
	Format string `yaml:"format"` // json or text
}

// HTTP configures the metrics and health listener.
type HTTP struct {
	Listen string `yaml:"listen"`
}

// Matrix configures the homeserver connection.
type Matrix struct {
	Homeserver      string   `yaml:"homeserver"`
	UserID          string   `yaml:"user_id"`
	DeviceName      string   `yaml:"device_name"`
	DisplayName     string   `yaml:"display_name"`
	InvitePolicy    string   `yaml:"invite_policy"` // same_server, any, list
	AllowedInviters []string `yaml:"allowed_inviters"`
	CommandPrefix   string   `yaml:"command_prefix"`
	E2EE            E2EE     `yaml:"e2ee"`
}

// E2EE configures end-to-end encryption.
type E2EE struct {
	Enabled               bool   `yaml:"enabled"`
	BootstrapCrossSigning bool   `yaml:"bootstrap_cross_signing"`
	RecoveryKeyFile       string `yaml:"recovery_key_file"`
	// ShareKeysMinTrust: "unverified" (default), "cross_signed_tofu" or
	// "cross_signed_verified". It controls which user devices receive room
	// keys from the bot.
	ShareKeysMinTrust string `yaml:"share_keys_min_trust"`
}

// Storage selects the database backend.
type Storage struct {
	Driver     string `yaml:"driver"` // sqlite or postgres
	SQLitePath string `yaml:"sqlite_path"`
}

// ModelPrice is the price of a model in USD per million tokens.
type ModelPrice struct {
	InputPerMTok      float64 `yaml:"input_per_mtok"`
	OutputPerMTok     float64 `yaml:"output_per_mtok"`
	CacheReadPerMTok  float64 `yaml:"cache_read_per_mtok"`
	CacheWritePerMTok float64 `yaml:"cache_write_per_mtok"`
}

// OpenAI configures an OpenAI-compatible Chat Completions backend ("bring
// your own model"). The API key, if the server needs one, comes from
// KITH_OPENAI_API_KEY.
type OpenAI struct {
	BaseURL        string        `yaml:"base_url"` // e.g. http://localhost:11434/v1
	Model          string        `yaml:"model"`
	CheapModel     string        `yaml:"cheap_model"` // default: model
	MaxTokens      int64         `yaml:"max_tokens"`
	MaxRetries     int           `yaml:"max_retries"`
	RequestTimeout time.Duration `yaml:"request_timeout"`
	// StructuredOutput is how JSON answers are requested: json_schema
	// (response_format with a schema), json_object, or prompt (schema in the
	// instructions only, for servers without response_format support).
	StructuredOutput string `yaml:"structured_output"`
	// StripThinking hides <think>…</think> reasoning that some local models
	// emit inline.
	StripThinking bool `yaml:"strip_thinking"`
	// AllowedModels are extra models room admins may pick with
	// `!agent config model`; model and cheap_model are always allowed.
	AllowedModels []string `yaml:"allowed_models"`
	// ChecklistTool controls when the live-checklist tool is offered:
	// always, with_tools (only in rooms with MCP tools enabled) or never.
	// Small models tend to call any tool they are given, even for a simple
	// question, so the default offers it only where tools are in play.
	ChecklistTool string `yaml:"checklist_tool"`
	// Pricing is optional (USD per million tokens). Unpriced models cost $0,
	// so use token budgets with self-hosted models.
	Pricing map[string]ModelPrice `yaml:"pricing"`
}

// ModelSettings is the resolved view of the active provider's settings.
type ModelSettings struct {
	Provider    string
	Model       string
	CheapModel  string
	Effort      string
	CheapEffort string
	MaxTokens   int64
	Pricing     map[string]ModelPrice
}

// LLM returns the settings of the configured provider.
func (c *Config) LLM() ModelSettings {
	if c.Provider == ProviderOpenAI {
		cheap := c.OpenAI.CheapModel
		if cheap == "" {
			cheap = c.OpenAI.Model
		}
		return ModelSettings{Provider: ProviderOpenAI, Model: c.OpenAI.Model, CheapModel: cheap, MaxTokens: c.OpenAI.MaxTokens, Pricing: c.OpenAI.Pricing}
	}
	return ModelSettings{
		Provider: ProviderAnthropic, Model: c.Anthropic.Model, CheapModel: c.Anthropic.CheapModel,
		Effort: c.Anthropic.Effort, CheapEffort: c.Anthropic.CheapEffort, MaxTokens: c.Anthropic.MaxTokens, Pricing: c.Anthropic.Pricing,
	}
}

// OfferChecklist reports whether the live-checklist tool is offered for a
// task, given whether the room has MCP tools enabled.
func (c *Config) OfferChecklist(roomHasTools bool) bool {
	if c.Provider != ProviderOpenAI {
		return true
	}
	switch c.OpenAI.ChecklistTool {
	case "never":
		return false
	case "with_tools":
		return roomHasTools
	}
	return true
}

// claudeModelRe matches Claude model IDs.
var claudeModelRe = regexp.MustCompile(`^claude-[a-z0-9][a-z0-9.\-]{1,60}$`)

// RoomModelAllowed reports whether a room may use model with the active
// provider: any Claude model ID with Anthropic; with an OpenAI-compatible
// server, only the configured models (operators decide what is served).
func (c *Config) RoomModelAllowed(model string) bool {
	if c.Provider != ProviderOpenAI {
		return claudeModelRe.MatchString(model)
	}
	return slices.Contains(c.RoomModelChoices(), model)
}

// RoomModelChoices lists the models rooms may pick with an OpenAI-compatible
// provider (nil with Anthropic, where any Claude model is allowed).
func (c *Config) RoomModelChoices() []string {
	if c.Provider != ProviderOpenAI {
		return nil
	}
	var out []string
	for _, m := range append([]string{c.OpenAI.Model, c.OpenAI.CheapModel}, c.OpenAI.AllowedModels...) {
		if m != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// Providers.
const (
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
)

// Anthropic configures the model provider.
type Anthropic struct {
	BaseURL         string                `yaml:"base_url"`
	Model           string                `yaml:"model"`
	CheapModel      string                `yaml:"cheap_model"`
	Effort          string                `yaml:"effort"`
	CheapEffort     string                `yaml:"cheap_effort"`
	MaxTokens       int64                 `yaml:"max_tokens"`
	MaxRetries      int                   `yaml:"max_retries"`
	RequestTimeout  time.Duration         `yaml:"request_timeout"`
	RefusalFallback bool                  `yaml:"refusal_fallback"`
	Pricing         map[string]ModelPrice `yaml:"pricing"`
}

// Agent configures task execution.
type Agent struct {
	Name                string        `yaml:"name"`
	SystemPromptFile    string        `yaml:"system_prompt_file"`
	MaxTurns            int           `yaml:"max_turns"`
	HistoryTokenBudget  int           `yaml:"history_token_budget"`
	HistoryMaxMessages  int           `yaml:"history_max_messages"`
	MemoryTokenBudget   int           `yaml:"memory_token_budget"`
	StreamEditInterval  time.Duration `yaml:"stream_edit_interval"`
	TaskTimeout         time.Duration `yaml:"task_timeout"`
	MaxConcurrentTasks  int           `yaml:"max_concurrent_tasks"`
	MemoryUpdateEnabled bool          `yaml:"memory_update_enabled"`
	MemoryMaxItems      int           `yaml:"memory_max_items"`
}

// Permissions configures power-level gates.
type Permissions struct {
	AdminPowerLevel    int `yaml:"admin_power_level"`
	MemoryPowerLevel   int `yaml:"memory_power_level"`
	ApprovalPowerLevel int `yaml:"approval_power_level"`
}

// Tools configures MCP tool servers.
type Tools struct {
	ApprovalTimeout time.Duration `yaml:"approval_timeout"`
	CallTimeout     time.Duration `yaml:"call_timeout"`
	MaxResultChars  int           `yaml:"max_result_chars"`
	Servers         []ToolServer  `yaml:"servers"`
}

// ToolServer is one MCP server.
type ToolServer struct {
	Name      string   `yaml:"name"`
	Transport string   `yaml:"transport"` // stdio, http, sse
	Command   []string `yaml:"command"`
	// Env lists environment variable NAMES passed through to a stdio server.
	// Values are never written in the config file.
	Env []string `yaml:"env"`
	URL string   `yaml:"url"`
	// HeadersFromEnv maps an HTTP header to the name of an environment
	// variable holding its value (for example Authorization: GITHUB_MCP_AUTH).
	HeadersFromEnv map[string]string `yaml:"headers_from_env"`
	DefaultClass   string            `yaml:"default_class"` // "", read, write
	Classes        map[string]string `yaml:"classes"`
}

// Limit is a daily cap. Zero means unlimited.
type Limit struct {
	DailyUSD    float64 `yaml:"daily_usd"`
	DailyTokens int64   `yaml:"daily_tokens"`
}

// Budget configures spend limits.
type Budget struct {
	Global      Limit `yaml:"global"`
	RoomDefault Limit `yaml:"room_default"`
}

// Audit configures the audit log.
type Audit struct {
	LogContent bool `yaml:"log_content"`
}

// Ambient configures ambient mode (off per room by default).
type Ambient struct {
	MaxPerHour      int `yaml:"max_per_hour"`
	MinMessageChars int `yaml:"min_message_chars"`
	ContextMessages int `yaml:"context_messages"`
}

// Scheduler configures scheduled tasks.
type Scheduler struct {
	Enabled    bool   `yaml:"enabled"`
	MaxPerRoom int    `yaml:"max_per_room"`
	Timezone   string `yaml:"timezone"`
}

// PII configures the pre-send filter.
type PII struct {
	Provider string  `yaml:"provider"` // none or http
	HTTP     PIIHTTP `yaml:"http"`
}

// PIIHTTP configures the HTTP sidecar filter.
type PIIHTTP struct {
	URL        string `yaml:"url"`
	RedactPath string `yaml:"redact_path"`
	// RestorePath, if set, is called to restore placeholders when the
	// redact response carries no token map (vault-style filters).
	RestorePath string        `yaml:"restore_path"`
	Timeout     time.Duration `yaml:"timeout"`
}

// Secrets holds credentials loaded from the environment or files.
type Secrets struct {
	MatrixPassword    Secret
	MatrixAccessToken Secret
	PickleKey         Secret
	RecoveryKey       Secret
	AnthropicAPIKey   Secret
	OpenAIAPIKey      Secret
	PostgresDSN       Secret
	PIIToken          Secret
}

// Defaults returns a Config with every default applied.
func Defaults() Config {
	return Config{
		Log:     Log{Level: "info", Format: "json"},
		DataDir: "./data",
		HTTP:    HTTP{Listen: ":9090"},
		Matrix: Matrix{
			DeviceName:    "kith",
			DisplayName:   "kith",
			InvitePolicy:  "same_server",
			CommandPrefix: "!agent",
			E2EE: E2EE{
				Enabled:               true,
				BootstrapCrossSigning: true,
				ShareKeysMinTrust:     "unverified",
			},
		},
		Storage:  Storage{Driver: "sqlite"},
		Provider: ProviderAnthropic,
		OpenAI: OpenAI{
			MaxTokens: 4096, MaxRetries: 2, RequestTimeout: 10 * time.Minute,
			StructuredOutput: "json_schema", StripThinking: true, ChecklistTool: "with_tools",
		},
		Anthropic: Anthropic{
			Model:           "claude-sonnet-5-5",
			CheapModel:      "claude-haiku-5-5",
			Effort:          "medium",
			CheapEffort:     "low",
			MaxTokens:       16000,
			MaxRetries:      3,
			RequestTimeout:  5 * time.Minute,
			RefusalFallback: true,
		},
		Agent: Agent{
			Name:                "kith",
			MaxTurns:            12,
			HistoryTokenBudget:  12000,
			HistoryMaxMessages:  60,
			MemoryTokenBudget:   3000,
			StreamEditInterval:  1500 * time.Millisecond,
			TaskTimeout:         20 * time.Minute,
			MaxConcurrentTasks:  8,
			MemoryUpdateEnabled: true,
			MemoryMaxItems:      100,
		},
		Permissions: Permissions{AdminPowerLevel: 50, MemoryPowerLevel: 0, ApprovalPowerLevel: 50},
		Tools: Tools{
			ApprovalTimeout: 10 * time.Minute,
			CallTimeout:     60 * time.Second,
			MaxResultChars:  20000,
		},
		Budget: Budget{
			Global:      Limit{DailyUSD: 50},
			RoomDefault: Limit{DailyUSD: 5},
		},
		Ambient:   Ambient{MaxPerHour: 3, MinMessageChars: 20, ContextMessages: 15},
		Scheduler: Scheduler{Enabled: true, MaxPerRoom: 10, Timezone: "UTC"},
		PII:       PII{Provider: "none", HTTP: PIIHTTP{RedactPath: "/redact", Timeout: 5 * time.Second}},
	}
}

// Load reads the YAML file at path (optional: "" means defaults only), applies
// environment overrides and secrets, fills derived defaults and validates.
func Load(path string) (*Config, error) {
	return load(path, os.LookupEnv)
}

func load(path string, lookup func(string) (string, bool)) (*Config, error) {
	cfg := Defaults()
	if path != "" {
		raw, err := os.ReadFile(path) //nolint:gosec // path is operator-provided
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	if err := applyEnv(&cfg, lookup); err != nil {
		return nil, err
	}
	secrets, err := loadSecrets(lookup)
	if err != nil {
		return nil, err
	}
	cfg.Secrets = secrets
	cfg.ApplyDerivedDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ApplyDerivedDefaults fills settings that default from other settings (paths under data_dir).
func (c *Config) ApplyDerivedDefaults() {
	if c.Storage.SQLitePath == "" {
		c.Storage.SQLitePath = filepath.Join(c.DataDir, "kith.db")
	}
	if c.Matrix.E2EE.RecoveryKeyFile == "" {
		c.Matrix.E2EE.RecoveryKeyFile = filepath.Join(c.DataDir, "recovery-key.txt")
	}
	if c.Matrix.DisplayName == "" {
		c.Matrix.DisplayName = c.Agent.Name
	}
}

// Validate checks the configuration for errors.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		add("log.level must be debug, info, warn or error")
	}
	switch c.Log.Format {
	case "json", "text":
	default:
		add("log.format must be json or text")
	}
	if c.Matrix.Homeserver == "" {
		add("matrix.homeserver is required")
	} else if u, err := url.Parse(c.Matrix.Homeserver); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		add("matrix.homeserver must be an http(s) URL")
	}
	if !strings.HasPrefix(c.Matrix.UserID, "@") || !strings.Contains(c.Matrix.UserID, ":") {
		add("matrix.user_id must be a full Matrix ID like @kith:example.org")
	}
	if c.Secrets.MatrixPassword.Empty() && c.Secrets.MatrixAccessToken.Empty() {
		add("one of KITH_MATRIX_PASSWORD or KITH_MATRIX_ACCESS_TOKEN (or their _FILE variants) must be set")
	}
	if c.Matrix.E2EE.Enabled && c.Secrets.PickleKey.Empty() {
		add("KITH_PICKLE_KEY (or KITH_PICKLE_KEY_FILE) is required when matrix.e2ee.enabled is true")
	}
	switch c.Matrix.E2EE.ShareKeysMinTrust {
	case "unverified", "cross_signed_tofu", "cross_signed_verified":
	default:
		add("matrix.e2ee.share_keys_min_trust must be unverified, cross_signed_tofu or cross_signed_verified")
	}
	switch c.Matrix.InvitePolicy {
	case "same_server", "any":
	case "list":
		if len(c.Matrix.AllowedInviters) == 0 {
			add("matrix.allowed_inviters must not be empty when invite_policy is list")
		}
	default:
		add("matrix.invite_policy must be same_server, any or list")
	}
	if !strings.HasPrefix(c.Matrix.CommandPrefix, "!") {
		add("matrix.command_prefix must start with '!'")
	}
	for _, a := range c.Admins {
		if !strings.HasPrefix(a, "@") || !strings.Contains(a, ":") {
			add("admins: %q is not a Matrix user ID", a)
		}
	}
	switch c.Storage.Driver {
	case "sqlite":
	case "postgres":
		if c.Secrets.PostgresDSN.Empty() {
			add("KITH_POSTGRES_DSN (or KITH_POSTGRES_DSN_FILE) is required when storage.driver is postgres")
		}
	default:
		add("storage.driver must be sqlite or postgres")
	}
	switch c.Provider {
	case ProviderAnthropic:
	case ProviderOpenAI:
		if u, err := url.Parse(c.OpenAI.BaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("openai.base_url must be an http(s) URL when provider is openai (e.g. http://localhost:11434/v1)")
		}
		if c.OpenAI.Model == "" {
			add("openai.model is required when provider is openai")
		}
		if c.OpenAI.MaxTokens < 256 {
			add("openai.max_tokens must be at least 256")
		}
		if c.OpenAI.MaxRetries < 0 {
			add("openai.max_retries must be >= 0")
		}
		switch c.OpenAI.ChecklistTool {
		case "always", "with_tools", "never":
		default:
			add("openai.checklist_tool must be always, with_tools or never")
		}
		switch c.OpenAI.StructuredOutput {
		case "json_schema", "json_object", "prompt":
		default:
			add("openai.structured_output must be json_schema, json_object or prompt")
		}
	default:
		add("provider must be anthropic or openai")
	}
	if c.Anthropic.Model == "" || c.Anthropic.CheapModel == "" {
		add("anthropic.model and anthropic.cheap_model are required")
	}
	for _, e := range []string{c.Anthropic.Effort, c.Anthropic.CheapEffort} {
		switch e {
		case "", "low", "medium", "high", "xhigh", "max":
		default:
			add("anthropic effort %q must be low, medium, high, xhigh or max", e)
		}
	}
	if c.Anthropic.MaxTokens < 256 {
		add("anthropic.max_tokens must be at least 256")
	}
	if c.Anthropic.MaxRetries < 0 {
		add("anthropic.max_retries must be >= 0")
	}
	if c.Agent.MaxTurns < 1 {
		add("agent.max_turns must be >= 1")
	}
	if c.Agent.MaxConcurrentTasks < 1 {
		add("agent.max_concurrent_tasks must be >= 1")
	}
	if c.Agent.HistoryTokenBudget < 0 || c.Agent.MemoryTokenBudget < 0 {
		add("agent token budgets must be >= 0")
	}
	if c.Tools.ApprovalTimeout <= 0 {
		add("tools.approval_timeout must be > 0")
	}
	names := map[string]bool{}
	for i, s := range c.Tools.Servers {
		if s.Name == "" || strings.ContainsAny(s.Name, " _/.") {
			add("tools.servers[%d].name must be non-empty and contain no spaces, underscores, dots or slashes", i)
		}
		if names[s.Name] {
			add("tools.servers[%d].name %q is duplicated", i, s.Name)
		}
		names[s.Name] = true
		switch s.Transport {
		case "stdio":
			if len(s.Command) == 0 {
				add("tools.servers[%d] (%s): command is required for stdio", i, s.Name)
			}
		case "http", "sse":
			if s.URL == "" {
				add("tools.servers[%d] (%s): url is required for %s", i, s.Name, s.Transport)
			}
		default:
			add("tools.servers[%d] (%s): transport must be stdio, http or sse", i, s.Name)
		}
		if s.DefaultClass != "" && s.DefaultClass != "read" && s.DefaultClass != "write" {
			add("tools.servers[%d] (%s): default_class must be read or write", i, s.Name)
		}
		for tool, class := range s.Classes {
			if class != "read" && class != "write" {
				add("tools.servers[%d] (%s): class of %q must be read or write", i, s.Name, tool)
			}
		}
	}
	if c.Budget.Global.DailyUSD < 0 || c.Budget.RoomDefault.DailyUSD < 0 ||
		c.Budget.Global.DailyTokens < 0 || c.Budget.RoomDefault.DailyTokens < 0 {
		add("budget limits must be >= 0")
	}
	if c.Ambient.MaxPerHour < 0 {
		add("ambient.max_per_hour must be >= 0")
	}
	if _, err := time.LoadLocation(c.Scheduler.Timezone); err != nil {
		add("scheduler.timezone: %v", err)
	}
	switch c.PII.Provider {
	case "none", "":
	case "http":
		if u, err := url.Parse(c.PII.HTTP.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			add("pii.http.url must be an http(s) URL when pii.provider is http")
		}
	default:
		add("pii.provider must be none or http")
	}
	return errors.Join(errs...)
}

// ServerName returns the homeserver domain part of the bot's user ID.
func (c *Config) ServerName() string {
	_, server, _ := strings.Cut(c.Matrix.UserID, ":")
	return server
}

// IsAdmin reports whether userID is a global admin.
func (c *Config) IsAdmin(userID string) bool {
	for _, a := range c.Admins {
		if a == userID {
			return true
		}
	}
	return false
}
