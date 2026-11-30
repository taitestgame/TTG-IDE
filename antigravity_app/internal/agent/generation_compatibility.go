package agent

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Narrow, documentation-confirmed route allowlist. No account access, prices or
// hard spending enforcement are inferred from protocol compatibility.
func ConfirmedGenerationModel(cfg AgentRuntimeConfig, now time.Time) error {
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Scheme != "https" || u.Host != "api.openai.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.TrimRight(u.Path, "/") != "/v1" {
		return fmt.Errorf("generation route not compatibility-confirmed")
	}
	switch cfg.Model {
	case "gpt-4.1-mini-2025-04-14", "gpt-4o-mini-2024-07-18":
	default:
		return fmt.Errorf("generation model snapshot not compatibility-confirmed")
	}
	// Official deprecation schedule checked during Phase3C4. Fail closed when
	// that support window ends; do not silently migrate to another model.
	if !now.Before(time.Date(2027, 1, 14, 0, 0, 0, 0, time.UTC)) {
		return fmt.Errorf("generation compatibility review expired")
	}
	return nil
}

func GenerationEndpoint(cfg AgentRuntimeConfig) (string, error) {
	endpoint, err := openAICompatibleEndpoint(cfg)
	if err != nil {
		return "", fmt.Errorf("generation route invalid")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && endpointIsLoopback(endpoint))) {
		return "", fmt.Errorf("generation requires HTTPS or host fixture")
	}
	return endpoint, nil
}
