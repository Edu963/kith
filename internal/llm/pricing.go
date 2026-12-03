package llm

import (
	"math"

	"github.com/Edu963/kith/internal/config"
)

// DefaultPricing is USD per million tokens (list prices; cache writes priced
// at the 5-minute TTL rate of 1.25× input). Operators can override any entry
// with anthropic.pricing in the config.
var DefaultPricing = map[string]config.ModelPrice{
	"claude-sonnet-5-5": {InputPerMTok: 2, OutputPerMTok: 10, CacheReadPerMTok: 0.10, CacheWritePerMTok: 2.5},
	"claude-sonnet-5":   {InputPerMTok: 2, OutputPerMTok: 10, CacheReadPerMTok: 0.20, CacheWritePerMTok: 2.5},
	"claude-haiku-5-5":  {InputPerMTok: 0.10, OutputPerMTok: 0.50, CacheReadPerMTok: 0.01, CacheWritePerMTok: 0.125},
	"claude-opus-5-5":   {InputPerMTok: 4, OutputPerMTok: 20, CacheReadPerMTok: 0.20, CacheWritePerMTok: 5},
	"claude-opus-5":     {InputPerMTok: 5, OutputPerMTok: 25, CacheReadPerMTok: 0.50, CacheWritePerMTok: 6.25},
	"claude-opus-4-8":   {InputPerMTok: 5, OutputPerMTok: 25, CacheReadPerMTok: 0.50, CacheWritePerMTok: 6.25},
	"claude-fable-5-2":  {InputPerMTok: 8, OutputPerMTok: 40, CacheReadPerMTok: 0.20, CacheWritePerMTok: 10},
	"claude-haiku-4-5":  {InputPerMTok: 1, OutputPerMTok: 5, CacheReadPerMTok: 0.10, CacheWritePerMTok: 1.25},
}

// Pricer computes costs.
type Pricer struct {
	table map[string]config.ModelPrice
	// fallback prices unknown models conservatively (the most expensive entry),
	// so that budgets are never under-counted.
	fallback config.ModelPrice
}

// NewPricer merges overrides over the defaults.
func NewPricer(overrides map[string]config.ModelPrice) *Pricer {
	p := &Pricer{table: map[string]config.ModelPrice{}}
	for k, v := range DefaultPricing {
		p.table[k] = v
	}
	for k, v := range overrides {
		p.table[k] = v
	}
	for _, v := range p.table {
		if v.InputPerMTok+v.OutputPerMTok > p.fallback.InputPerMTok+p.fallback.OutputPerMTok {
			p.fallback = v
		}
	}
	return p
}

// Known reports whether model has a price entry.
func (p *Pricer) Known(model string) bool {
	_, ok := p.table[model]
	return ok
}

// CostMicros returns the cost in micro-USD (rounded up).
func (p *Pricer) CostMicros(model string, u Usage) int64 {
	price, ok := p.table[model]
	if !ok {
		price = p.fallback
	}
	// USD per MTok == micro-USD per token.
	micros := float64(u.InputTokens)*price.InputPerMTok +
		float64(u.OutputTokens)*price.OutputPerMTok +
		float64(u.CacheReadTokens)*price.CacheReadPerMTok +
		float64(u.CacheWriteTokens)*price.CacheWritePerMTok
	return int64(math.Ceil(micros))
}

// NewLocalPricer prices only the models listed in overrides; every other
// model costs nothing. Used for self-hosted, OpenAI-compatible backends,
// where per-token prices don't apply (use token budgets instead).
func NewLocalPricer(overrides map[string]config.ModelPrice) *Pricer {
	p := &Pricer{table: map[string]config.ModelPrice{}}
	for k, v := range overrides {
		p.table[k] = v
	}
	return p
}

// PricerFor returns the pricer for the configured provider.
func PricerFor(cfg *config.Config) *Pricer {
	if cfg.Provider == config.ProviderOpenAI {
		return NewLocalPricer(cfg.OpenAI.Pricing)
	}
	return NewPricer(cfg.Anthropic.Pricing)
}
