package bot

import (
	"log/slog"

	"github.com/Edu963/kith/internal/config"
	"github.com/Edu963/kith/internal/llm"
)

// newModelClient builds the client for the configured provider and logs
// anything an operator should know about its setup.
func newModelClient(cfg *config.Config, pricer *llm.Pricer, log *slog.Logger) llm.Client {
	settings := cfg.LLM()
	models := []string{settings.Model}
	if settings.CheapModel != settings.Model {
		models = append(models, settings.CheapModel)
	}
	llog := log.With("component", "llm", "provider", settings.Provider)
	if settings.Provider == config.ProviderOpenAI {
		o := cfg.OpenAI
		llog.Info("using an OpenAI-compatible model server", "base_url", o.BaseURL, "model", settings.Model, "cheap_model", settings.CheapModel)
		usdCap := cfg.Budget.Global.DailyUSD > 0 || cfg.Budget.RoomDefault.DailyUSD > 0
		for _, m := range models {
			if usdCap && !pricer.Known(m) {
				llog.Warn("model has no price, so USD budgets never count it — set budget daily_tokens or openai.pricing", "model", m)
			}
		}
		return llm.NewOpenAI(llm.OpenAIOptions{
			BaseURL: o.BaseURL, APIKey: cfg.Secrets.OpenAIAPIKey, MaxRetries: o.MaxRetries,
			RequestTimeout: o.RequestTimeout, StructuredOutput: o.StructuredOutput, StripThinking: o.StripThinking,
			Log: llog,
		})
	}
	for _, m := range models {
		if !pricer.Known(m) {
			llog.Warn("no price known for model; costs are estimated at the most expensive known rate — set anthropic.pricing", "model", m)
		}
	}
	a := cfg.Anthropic
	if cfg.Secrets.AnthropicAPIKey.Empty() {
		llog.Warn("ANTHROPIC_API_KEY is not set; model calls will fail unless the SDK finds other credentials")
	}
	return llm.NewAnthropic(llm.AnthropicOptions{
		APIKey: cfg.Secrets.AnthropicAPIKey, BaseURL: a.BaseURL, MaxRetries: a.MaxRetries,
		RefusalFallback: a.RefusalFallback, RequestTimeout: a.RequestTimeout, Log: llog,
	})
}
