// File: internal/agent/personality.go
// Purpose: Configurable Assistant personality, proactivity, tone, verbosity, addressing style,
//          and humor settings persisted via existing Assistant settings (no separate DB table,
//          no hardcoded emotion keyword classifiers or robotic templates).

package agent

import (
	"fmt"
	"strings"
)

// AssistantPersonalityConfig controls how TTG Assistant communicates while preserving
// truthfulness, evidence grounding, and zero fabricated emotions or sycophancy.
type AssistantPersonalityConfig struct {
	Personality     string `json:"personality"`     // "balanced" | "warm" | "analytical" | "witty" | "direct"
	Proactivity     string `json:"proactivity"`     // "low" | "balanced" | "high"
	Tone            string `json:"tone"`            // "natural" | "casual" | "professional" | "playful"
	Verbosity       string `json:"verbosity"`       // "concise" | "adaptive" | "detailed"
	AddressingStyle string `json:"addressingStyle"` // "auto" | "ban_minh" | "anh_em" | "neutral"
	Humor           string `json:"humor"`           // "off" | "subtle" | "playful"
}

// DefaultAssistantPersonalityConfig returns natural, intelligent, proactive bilingual defaults.
func DefaultAssistantPersonalityConfig() AssistantPersonalityConfig {
	return AssistantPersonalityConfig{
		Personality:     "balanced",
		Proactivity:     "high",
		Tone:            "natural",
		Verbosity:       "adaptive",
		AddressingStyle: "auto",
		Humor:           "subtle",
	}
}

// Normalize clamps empty or unrecognized fields safely to canonical values.
func (c AssistantPersonalityConfig) Normalize() AssistantPersonalityConfig {
	def := DefaultAssistantPersonalityConfig()
	switch strings.ToLower(strings.TrimSpace(c.Personality)) {
	case "balanced", "warm", "analytical", "witty", "direct":
		c.Personality = strings.ToLower(strings.TrimSpace(c.Personality))
	default:
		c.Personality = def.Personality
	}
	switch strings.ToLower(strings.TrimSpace(c.Proactivity)) {
	case "low", "balanced", "high":
		c.Proactivity = strings.ToLower(strings.TrimSpace(c.Proactivity))
	default:
		c.Proactivity = def.Proactivity
	}
	switch strings.ToLower(strings.TrimSpace(c.Tone)) {
	case "natural", "casual", "professional", "playful":
		c.Tone = strings.ToLower(strings.TrimSpace(c.Tone))
	default:
		c.Tone = def.Tone
	}
	switch strings.ToLower(strings.TrimSpace(c.Verbosity)) {
	case "concise", "adaptive", "detailed":
		c.Verbosity = strings.ToLower(strings.TrimSpace(c.Verbosity))
	default:
		c.Verbosity = def.Verbosity
	}
	switch strings.ToLower(strings.TrimSpace(c.AddressingStyle)) {
	case "auto", "ban_minh", "anh_em", "neutral":
		c.AddressingStyle = strings.ToLower(strings.TrimSpace(c.AddressingStyle))
	default:
		c.AddressingStyle = def.AddressingStyle
	}
	switch strings.ToLower(strings.TrimSpace(c.Humor)) {
	case "off", "subtle", "playful":
		c.Humor = strings.ToLower(strings.TrimSpace(c.Humor))
	default:
		c.Humor = def.Humor
	}
	return c
}

// Validate checks explicit user-submitted settings strictly so invalid values are rejected cleanly.
func (c AssistantPersonalityConfig) Validate() error {
	check := func(field, val string, allowed ...string) error {
		v := strings.ToLower(strings.TrimSpace(val))
		if v == "" {
			return nil
		}
		for _, a := range allowed {
			if v == a {
				return nil
			}
		}
		return fmt.Errorf("invalid %s=%q (allowed: %s)", field, val, strings.Join(allowed, ", "))
	}
	if err := check("personality", c.Personality, "balanced", "warm", "analytical", "witty", "direct"); err != nil {
		return err
	}
	if err := check("proactivity", c.Proactivity, "low", "balanced", "high"); err != nil {
		return err
	}
	if err := check("tone", c.Tone, "natural", "casual", "professional", "playful"); err != nil {
		return err
	}
	if err := check("verbosity", c.Verbosity, "concise", "adaptive", "detailed"); err != nil {
		return err
	}
	if err := check("addressingStyle", c.AddressingStyle, "auto", "ban_minh", "anh_em", "neutral"); err != nil {
		return err
	}
	if err := check("humor", c.Humor, "off", "subtle", "playful"); err != nil {
		return err
	}
	return nil
}

// PromptDirective renders a single token-efficient instruction line for Section 3 of the system prompt,
// encoding personality, emotional attunement, humor calibration, and consistent addressing (M2).
func (c AssistantPersonalityConfig) PromptDirective() string {
	n := c.Normalize()
	addrDesc := "match the user's register consistently across follow-ups without repeating their full name"
	switch n.AddressingStyle {
	case "ban_minh":
		addrDesc = "consistent Vietnamese peer style (mình / bạn) or natural English equivalent"
	case "anh_em":
		addrDesc = "warm, respectful Vietnamese style (em / anh-chị) without stiff boilerplate"
	case "neutral":
		addrDesc = "clear neutral addressing (tôi / bạn or concise English)"
	}
	humorDesc := "use light, intelligent wit when fitting without distracting from facts"
	switch n.Humor {
	case "off":
		humorDesc = "keep tone clear and direct with no jokes"
	case "playful":
		humorDesc = "welcome warm banter and playful wit in casual chat while staying crisp on technical work"
	}
	return fmt.Sprintf(
		"Style: personality=%s | proactivity=%s | tone=%s | verbosity=%s | humor=%s (%s) | addressing=%s (%s). Greet at most once on an initial greeting turn; never repeat greetings or the user's full name on follow-up turns—answer directly. Read emotional nuance naturally without fabricating human feelings or sycophancy.",
		n.Personality, n.Proactivity, n.Tone, n.Verbosity, n.Humor, humorDesc, n.AddressingStyle, addrDesc,
	)
}
