// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

// Package models holds the gateway's model table as the launcher uses it.
package models

import (
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// BillingSource identifies whether inference is billed by Aiven or directly by an upstream
// provider.
type BillingSource string

const (
	// BillingSourceAiven marks Aiven-billed models (the default when billing_source is omitted).
	BillingSourceAiven BillingSource = "aiven"
	// BillingSourceProvider marks models billed directly through an organization provider credential.
	BillingSourceProvider BillingSource = "provider"
)

// Model is one granted alias. Prices and context are nullable: absent is not zero.
type Model struct {
	Alias string
	// Owner is the catalogue's owned_by and Name its display name; either is empty when the entry omits it.
	Owner, Name string
	// Provider is the catalogue's upstream vendor identifier when supplied; empty when omitted.
	Provider string
	// BillingSource identifies who bills usage; empty defaults to BillingSourceAiven.
	BillingSource BillingSource
	// Type is the catalogue's model type (chat, embedding, rerank or decision); nil when the entry
	// omits the field or sends null or an empty string, so IsNonChat falls back to alias inference.
	Type     *string
	InUSD1M  *float64
	OutUSD1M *float64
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

// FindChat returns the model with alias when it can serve chat. Coding commands resolve every
// saved, picked or configured alias through it, so a granted embedding, rerank or decision model
// stays listed but is never chosen for or probed by a chat harness.
func FindChat(ms []Model, alias string) (Model, bool) {
	if m, ok := Find(ms, alias); ok && !m.IsNonChat() {
		return m, true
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
	ms = chatModels(ms)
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
	ms = chatModels(ms)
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

// FirstAlias returns the first non-router chat alias in sorted order, else the router when granted;
// "" when ms holds no chat-capable model.
func FirstAlias(ms []Model) string {
	sorted := Sorted(chatModels(ms))
	for _, m := range sorted {
		if m.Alias != Router {
			return m.Alias
		}
	}
	if len(sorted) > 0 {
		return sorted[0].Alias
	}
	return ""
}

// chatModels is ms without the models IsNonChat rejects. Every default and protocol-check pick
// goes through it, so a curated alias the catalogue types as non-chat is never chosen.
func chatModels(ms []Model) []Model {
	return slices.DeleteFunc(slices.Clone(ms), Model.IsNonChat)
}

// IsNonChat reports whether m cannot serve chat or coding completions and must not be chosen as a
// default or protocol-check representative. A non-empty listed type decides: the gateway refuses
// every non-chat type on its chat endpoints. Entries whose type is omitted, null, or blank fall
// back to checking whether the alias names an embedding, reranker, or SystemOne decision model
// (such as clef).
func (m Model) IsNonChat() bool {
	if m.Type != nil {
		if t := strings.TrimSpace(*m.Type); t != "" {
			return !strings.EqualFold(t, "chat")
		}
	}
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

// EffectiveBillingSource returns BillingSourceAiven when billing_source is empty or "aiven",
// BillingSourceProvider when it is "provider", and the lower-cased unknown value otherwise.
func (m Model) EffectiveBillingSource() BillingSource {
	trimmed := strings.TrimSpace(string(m.BillingSource))
	switch {
	case trimmed == "" || strings.EqualFold(trimmed, string(BillingSourceAiven)):
		return BillingSourceAiven
	case strings.EqualFold(trimmed, string(BillingSourceProvider)):
		return BillingSourceProvider
	default:
		return BillingSource(strings.ToLower(trimmed))
	}
}

// BillingProvider returns the display name of the upstream provider for m, or "" when unknown.
// It prefers the explicit catalogue provider field, then falls back to the reviewed publisher
// rules in groups.go without prefix or placeholder-owner heuristics.
func (m Model) BillingProvider() string {
	if p := strings.TrimSpace(m.Provider); p != "" {
		if label, ok := owners[strings.ToLower(p)]; ok {
			return label
		}
		return p
	}
	if o := m.owner(); o != "" && o != "Aiven" {
		return o
	}
	if k, ok := m.reviewed(); ok && k.publisher != "" {
		return k.publisher
	}
	if o := m.owner(); o != "" {
		return o
	}
	return ""
}

// FormatUSDPerMillion formats a single USD-per-million-tokens price as "$X / M", or "" when
// invalid.
func FormatUSDPerMillion(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return ""
	}
	if v == 0 {
		v = 0 // Negative zero would print as "-0".
	}
	return "$" + strconv.FormatFloat(v, 'f', -1, 64) + " / M"
}

// BillingLabel formats how m is billed: "Billed by <Provider>" for provider-billed entries
// (even when Aiven prices are null or zero), "$X / M" prices for Aiven-billed entries with a
// positive rate (keeping explicit "$0 / M" on asymmetric prices), or "" when prices are absent,
// all zero (such as the aiven-model router), or billing_source is unrecognized.
func (m Model) BillingLabel() string {
	switch m.EffectiveBillingSource() {
	case BillingSourceProvider:
		if provider := m.BillingProvider(); provider != "" {
			return "Billed by " + provider
		}
		return "Billed by provider"
	case BillingSourceAiven:
		inOK, outOK := validPrice(m.InUSD1M), validPrice(m.OutUSD1M)
		if !inOK && !outOK {
			return ""
		}
		if inOK && outOK {
			if *m.InUSD1M == 0 && *m.OutUSD1M == 0 {
				return ""
			}
			return FormatUSDPerMillion(*m.InUSD1M) + " in · " +
				FormatUSDPerMillion(*m.OutUSD1M) + " out"
		}
		if inOK {
			return FormatUSDPerMillion(*m.InUSD1M) + " in"
		}
		return FormatUSDPerMillion(*m.OutUSD1M) + " out"
	default:
		return ""
	}
}

// Priced reports whether m is billed by Aiven, lists both base prices, every listed rate is
// finite and non-negative, and at least one rate is positive. An all-zero price list leaves the
// harness's unknown-price default.
func (m Model) Priced() bool {
	if m.EffectiveBillingSource() != BillingSourceAiven {
		return false
	}
	if !validPrice(m.InUSD1M) || !validPrice(m.OutUSD1M) {
		return false
	}
	hasPositive := false
	for _, rate := range []*float64{m.InUSD1M, m.OutUSD1M, m.CacheReadUSD1M, m.CacheWriteUSD1M} {
		if rate == nil {
			continue
		}
		if !validPrice(rate) {
			return false
		}
		hasPositive = hasPositive || *rate > 0
	}
	return hasPositive
}

func validPrice(p *float64) bool {
	return p != nil && !math.IsNaN(*p) && !math.IsInf(*p, 0) && *p >= 0
}
