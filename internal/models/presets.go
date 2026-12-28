// Copyright (c) 2026 Aiven, Helsinki, Finland. https://aiven.io/

package models

import (
	"cmp"
	"slices"
	"strings"
)

// PresetID identifies a curated v1 model preset.
type PresetID string

const (
	PresetAnthropic  PresetID = "anthropic"
	PresetOpenAI     PresetID = "openai"
	PresetGemini     PresetID = "gemini"
	PresetOpenWeight PresetID = "open-weight"
)

// Preset is a curated model bundle resolved against a key's granted catalogue.
type Preset struct {
	ID     PresetID
	Name   string
	Main   string
	Opus   string
	Sonnet string
	Haiku  string
	Fable  string
}

var (
	anthropicSonnetOrder = []string{
		"claude-sonnet-5-5", "claude-sonnet-5", "claude-sonnet-4-6", "claude-sonnet-4-5", "claude-sonnet",
	}
	anthropicOpusOrder = []string{
		"claude-opus-5-5", "claude-opus-5", "claude-opus-4-8", "claude-opus-4-7",
		"claude-opus-4-6", "claude-opus-4-5", "claude-opus",
	}
	anthropicFableOrder = []string{
		"claude-fable-5-2",
		"claude-fable-5-1",
		"claude-fable",
		"claude-opus-5-5",
	}
	anthropicHaikuOrder = []string{
		"claude-haiku-5-5", "claude-haiku-5.5", "claude-haiku-4-5", "claude-haiku",
	}
	openAIOrder = []string{
		"gpt-6.2-sol", "gpt-6.1-sol", "gpt-6-sol", "gpt-6.2-astra", "gpt-6.1-terra",
		"gpt-5.4", "gpt-5.5",
	}
	geminiMainOrder = []string{
		"gemini-4-neon", "gemini-4-carbon", "gemini-4-argon",
		"gemini-3.8-pro", "gemini-3.5-pro", "gemini-2.5-pro",
	}
	geminiFastOrder = []string{
		"gemini-4-hydrogen", "gemini-3.8-flash", "gemini-3.5-flash",
		"gemini-3.5-flash-lite", "gemini-2.5-flash",
	}
	openWeightMainOrder = []string{
		"deepseek-v4.1", "deepseek-v4", "deepseek-v4.1-flash-1017", "deepseek-v4.1-flash",
		"deepseek-v3.5", "deepseek-v3.2", "glm-5.4", "kimi-k3.1-pro", "glm-5.3", "glm-5",
		"qwen4-max", "qwen3.8-max", "qwen3-coder-480b", "gpt-oss-120b", "kimi-k3",
		"muse-spark-open", "minimax-m3", "minimax-m2.5", "inkling-2-small", "glm-4.7",
		"deepseek-v3.1", "kimi-k2.5", "qwen3-235b", "devstral-2-123b",
	}
	openWeightFastOrder = []string{
		"deepseek-v4.1-flash-1017", "deepseek-v4.1-flash", "glm-5.3-flash", "minimax-m3.1-flash",
		"inkling-2-mini", "hy4-flash", "glm-4.7-flash", "nemotron-lightning-3.5-30b-a3b",
		"qwen3-coder-30b", "gpt-oss-20b", "gemma-3-27b", "nemotron-nano-3-30b",
	}
)

// Presets returns the curated v1 presets that have at least one granted primary model in ms,
// ordered Anthropic, OpenAI, Gemini, Open-weight.
func Presets(ms []Model) []Preset {
	var out []Preset
	for _, id := range []PresetID{PresetAnthropic, PresetOpenAI, PresetGemini, PresetOpenWeight} {
		if p, ok := FindPreset(ms, id); ok {
			out = append(out, p)
		}
	}
	return out
}

// FindPreset resolves id against ms, returning false when ms grants none of that preset's primary models.
func FindPreset(ms []Model, id PresetID) (Preset, bool) {
	ms = chatModels(ms)
	switch id {
	case PresetAnthropic:
		own := claudeModels(ms)
		// A granted Claude model outside the curated orders still keeps Claude Code on Claude.
		return anthropicPreset(own)
	case PresetOpenAI:
		main := openAIMain(ms)
		if main == "" {
			return Preset{}, false
		}
		return Preset{
			ID:     PresetOpenAI,
			Name:   "OpenAI",
			Main:   main,
			Opus:   main,
			Sonnet: main,
			Haiku:  main,
			Fable:  main,
		}, true
	case PresetGemini:
		main := geminiMain(ms)
		if main == "" {
			return Preset{}, false
		}
		haiku := cmp.Or(FirstGranted(ms, geminiFastOrder...), main)
		return Preset{
			ID:     PresetGemini,
			Name:   "Gemini",
			Main:   main,
			Opus:   main,
			Sonnet: main,
			Haiku:  haiku,
			Fable:  main,
		}, true
	case PresetOpenWeight:
		main := FirstGranted(ms, openWeightMainOrder...)
		if main == "" {
			return Preset{}, false
		}
		haiku := cmp.Or(FirstGranted(ms, openWeightFastOrder...), main)
		return Preset{
			ID:     PresetOpenWeight,
			Name:   "Open-weight",
			Main:   main,
			Opus:   main,
			Sonnet: main,
			Haiku:  haiku,
			Fable:  main,
		}, true
	}
	return Preset{}, false
}

func openAIMain(ms []Model) string {
	if a := FirstGranted(ms, openAIOrder...); a != "" {
		return a
	}
	for _, m := range Sorted(ms) {
		if strings.HasPrefix(m.Alias, "gpt-") && m.Alias != "gpt-oss" &&
			!strings.HasPrefix(m.Alias, "gpt-oss-") {
			return m.Alias
		}
	}
	return ""
}

func geminiMain(ms []Model) string {
	if a := FirstGranted(ms, geminiMainOrder...); a != "" {
		return a
	}
	for _, m := range Sorted(ms) {
		if !m.IsNonChat() && strings.HasPrefix(m.Alias, "gemini-") &&
			!strings.Contains(m.Alias, "flash") {
			return m.Alias
		}
	}
	if a := FirstGranted(ms, geminiFastOrder...); a != "" {
		return a
	}
	for _, m := range Sorted(ms) {
		if !m.IsNonChat() && strings.HasPrefix(m.Alias, "gemini-") {
			return m.Alias
		}
	}
	return ""
}

// OpenWeightOrFirst returns the first granted Open-weight model in preference order, else FirstAlias.
func OpenWeightOrFirst(ms []Model) string {
	ms = chatModels(ms)
	if a := FirstGranted(ms, openWeightMainOrder...); a != "" {
		return a
	}
	if a := FirstGranted(ms, openWeightFastOrder...); a != "" {
		return a
	}
	return FirstAlias(ms)
}

// anthropicPreset is the Anthropic preset from the curated orders over ms, falling back to
// FirstAlias(ms) when none of them is granted; false when ms is empty.
func anthropicPreset(ms []Model) (Preset, bool) {
	sonnet := FirstGranted(ms, anthropicSonnetOrder...)
	opus := FirstGranted(ms, anthropicOpusOrder...)
	haiku := FirstGranted(ms, anthropicHaikuOrder...)
	main := cmp.Or(sonnet, opus, haiku, FirstAlias(ms))
	if main == "" {
		return Preset{}, false
	}
	opus = cmp.Or(opus, main)
	sonnet = cmp.Or(sonnet, main)
	haiku = cmp.Or(haiku, main)
	fable := cmp.Or(FirstGranted(ms, anthropicFableOrder...), opus, main)
	return Preset{
		ID:     PresetAnthropic,
		Name:   "Anthropic",
		Main:   main,
		Opus:   opus,
		Sonnet: sonnet,
		Haiku:  haiku,
		Fable:  fable,
	}, true
}

// IsClaude reports whether m is an Anthropic model: the catalogue files it under Anthropic, or its
// publisher is missing or not one the CLI has reviewed and the alias starts with claude-, in any
// case. A model a known vendor owns, such as an Aiven-owned claude-opus-5-5, is not.
func (m Model) IsClaude() bool {
	switch g := m.Group(); {
	case g == "Anthropic":
		return true
	case g == UnknownGroup, g != RoutingGroup && !knownPublisher(g):
		return strings.HasPrefix(strings.ToLower(m.Alias), "claude-")
	}
	return false
}

// claudeModels is ms without the models IsClaude rejects.
func claudeModels(ms []Model) []Model {
	return slices.DeleteFunc(slices.Clone(ms), func(m Model) bool { return !m.IsClaude() })
}

// AnthropicTiers returns the first granted Anthropic model of each Claude tier's own order, matched
// in any case. A tier the key grants none of stays empty, where FindPreset would fill it from
// another tier.
func AnthropicTiers(ms []Model) Preset {
	spelled := map[string]string{}
	var own []Model
	for _, m := range chatModels(ms) {
		if lower := strings.ToLower(m.Alias); m.IsClaude() {
			spelled[lower] = m.Alias
			own = append(own, Model{Alias: lower})
		}
	}
	return Preset{
		ID:     PresetAnthropic,
		Name:   "Anthropic",
		Opus:   spelled[FirstGranted(own, anthropicOpusOrder...)],
		Sonnet: spelled[FirstGranted(own, anthropicSonnetOrder...)],
		Haiku:  spelled[FirstGranted(own, anthropicHaikuOrder...)],
		Fable:  spelled[FirstGranted(own, anthropicFableOrder...)],
	}
}
