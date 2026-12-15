// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package models holds the gateway's model table as the launcher uses it.
package models

import (
	"math"
	"slices"
	"sort"
	"strings"
)

// Model is one granted alias. Prices and context are nullable: absent is not zero.
type Model struct {
	Alias string
	// Owner is the catalogue's owned_by and Name its display name; either is empty when the entry omits it.
	Owner, Name string
	InUSD1M     *float64
	OutUSD1M    *float64
	// CacheReadUSD1M and CacheWriteUSD1M price prompt-cache reads and writes per million tokens.
	CacheReadUSD1M, CacheWriteUSD1M *float64
	Context                         *int
	// MaxOutput is the most tokens one response may hold.
	MaxOutput *int
}

// Router is the AI Gateway's model-picking alias.
const Router = "aiven-model"

// Sorted returns a copy ordered by alias in byte order.
func Sorted(ms []Model) []Model {
	out := append([]Model(nil), ms...)
	sort.Slice(out, func(i, j int) bool { return out[i].Alias < out[j].Alias })
	return out
}

// Find returns the model with alias.
func Find(ms []Model, alias string) (Model, bool) {
	for _, m := range ms {
		if m.Alias == alias {
			return m, true
		}
	}
	return Model{}, false
}

// FirstGranted returns the first of aliases the table grants, or "".
func FirstGranted(ms []Model, aliases ...string) string {
	for _, a := range aliases {
		if _, ok := Find(ms, a); ok {
			return a
		}
	}
	return ""
}

// DefaultAlias returns the first chat alias in sorted order with prefix, else SonnetOrFirst.
func DefaultAlias(ms []Model, prefix string) string {
	for _, m := range Sorted(ms) {
		if !m.IsNonChat() && strings.HasPrefix(m.Alias, prefix) {
			return m.Alias
		}
	}
	return SonnetOrFirst(ms)
}

// SonnetOrFirst returns the first granted Anthropic-owned Sonnet, else the Anthropic, OpenAI, Gemini or Open-weight
// preference order, else FirstAlias.
func SonnetOrFirst(ms []Model) string {
	if a := FirstGranted(
		claudeModels(ms),
		"claude-sonnet-5-5",
		"claude-sonnet",
		"claude-sonnet-5",
		"claude-sonnet-4-6",
		"claude-sonnet-4-5",
	); a != "" {
		return a
	}
	if p, ok := FindPreset(ms, PresetAnthropic); ok {
		return p.Main
	}
	if p, ok := FindPreset(ms, PresetOpenAI); ok {
		return p.Main
	}
	if p, ok := FindPreset(ms, PresetGemini); ok {
		return p.Main
	}
	return OpenWeightOrFirst(ms)
}

// CodexOrFirst returns the preferred OpenAI non-gpt-oss alias when granted, else SonnetOrFirst.
func CodexOrFirst(ms []Model) string {
	if a := openAIMain(ms); a != "" {
		return a
	}
	return SonnetOrFirst(ms)
}

// FirstNotIn returns the first non-router chat alias in sorted order not in used, else FirstAlias.
func FirstNotIn(ms []Model, used ...string) string {
	for _, m := range Sorted(ms) {
		if m.Alias != Router && !m.IsNonChat() && !slices.Contains(used, m.Alias) {
			return m.Alias
		}
	}
	return FirstAlias(ms)
}

// FirstAlias returns the first non-router chat alias in sorted order, else the router when granted,
// else the first alias in sorted order; "" when empty.
func FirstAlias(ms []Model) string {
	sorted := Sorted(ms)
	for _, m := range sorted {
		if m.Alias != Router && !m.IsNonChat() {
			return m.Alias
		}
	}
	for _, m := range sorted {
		if m.Alias == Router {
			return m.Alias
		}
	}
	if len(sorted) > 0 {
		return sorted[0].Alias
	}
	return ""
}

// IsNonChat reports whether m's alias names an embedding, reranker or SystemOne decision model
// (such as clef), which cannot serve chat or coding completions and must not be chosen as a
// default or protocol-check representative.
func (m Model) IsNonChat() bool {
	for _, tok := range strings.FieldsFunc(strings.ToLower(m.Alias), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		switch tok {
		case "embed", "embedding", "embeddings", "rerank", "reranker", "rerankers", "clef":
			return true
		}
	}
	return false
}

// Priced reports whether m lists both base prices, every listed rate is finite and non-negative,
// and at least one rate is positive. An all-zero price list leaves the harness's unknown-price default.
func (m Model) Priced() bool {
	if m.InUSD1M == nil || m.OutUSD1M == nil {
		return false
	}
	hasPositive := false
	for _, rate := range []*float64{m.InUSD1M, m.OutUSD1M, m.CacheReadUSD1M, m.CacheWriteUSD1M} {
		if rate == nil {
			continue
		}
		if *rate < 0 || math.IsNaN(*rate) || math.IsInf(*rate, 0) {
			return false
		}
		hasPositive = hasPositive || *rate > 0
	}
	return hasPositive
}
