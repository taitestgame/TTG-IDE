package experiments

import (
	"fmt"
	"time"
)

const (
	DeterministicFixture = "DETERMINISTIC_FIXTURE"
	ScriptedModel        = "SCRIPTED_MODEL"
	LiveModel            = "LIVE_MODEL"
	LiveGeneration       = "LIVE_MODEL_GENERATION"
	GenerationFixture    = "GENERATION_FIXTURE"
)

type ResearchBudget struct {
	MaxModelRequests    int     `json:"max_model_requests"`
	MaxInputTokens      int     `json:"max_input_tokens"`
	MaxOutputTokens     int     `json:"max_output_tokens"`
	MaxCostUSD          float64 `json:"max_cost_usd"`
	MaxVariants         int     `json:"max_variants"`
	MaxRepairs          int     `json:"max_repairs"`
	WallSeconds         int     `json:"wall_seconds"`
	MaxConcurrentTrials int     `json:"max_concurrent_trials"`
}

func DefaultResearchBudget() ResearchBudget {
	return ResearchBudget{MaxModelRequests: 24, MaxInputTokens: 2_000_000, MaxOutputTokens: 128_000, MaxCostUSD: 0, MaxVariants: 4, MaxRepairs: 1, WallSeconds: 600, MaxConcurrentTrials: 1}
}
func (b ResearchBudget) validate() error {
	if b.MaxModelRequests < 1 || b.MaxModelRequests > 100 || b.MaxInputTokens < 1 || b.MaxInputTokens > 8_000_000 || b.MaxOutputTokens < 1 || b.MaxOutputTokens > 256_000 || b.MaxCostUSD != 0 || b.MaxVariants < 2 || b.MaxVariants > 6 || b.MaxRepairs < 0 || b.MaxRepairs > 2 || b.WallSeconds < 1 || b.WallSeconds > 900 || b.MaxConcurrentTrials != 1 {
		return fmt.Errorf("invalid research budget; live pricing/cost unsupported")
	}
	return nil
}

type ResearchHypothesis struct {
	ID                 string   `json:"id"`
	Rationale          string   `json:"rationale"`
	ExpectedOutcome    string   `json:"expected_outcome"`
	SourceReferences   []string `json:"source_references"`
	AcceptanceCriteria string   `json:"acceptance_criteria"`
}
type ResearchRequest struct {
	ID                       string    `json:"id"`
	Stage                    string    `json:"stage"`
	Candidate                string    `json:"candidate"`
	Status                   string    `json:"status"`
	InputBytes               int       `json:"input_bytes"`
	OutputReservation        int       `json:"output_reservation"`
	OutputBytes              int       `json:"output_bytes"`
	DurationMS               int64     `json:"duration_ms"`
	InputDigest              string    `json:"input_digest"`
	ResponseDigest           string    `json:"response_digest,omitempty"`
	Error                    string    `json:"error,omitempty"`
	SyntheticUsage           bool      `json:"synthetic_usage"`
	ProviderPromptTokens     int       `json:"provider_prompt_tokens,omitempty"`
	ProviderCompletionTokens int       `json:"provider_completion_tokens,omitempty"`
	StartedAt                time.Time `json:"started_at"`
}
type ResearchAttempt struct {
	AttemptID           string   `json:"attempt_id,omitempty"`
	ParentAttemptID     string   `json:"parent_attempt_id,omitempty"`
	BaselineFingerprint string   `json:"baseline_fingerprint,omitempty"`
	ModelRequestIDs     []string `json:"model_request_ids,omitempty"`
	ReceiptDigests      []string `json:"receipt_digests,omitempty"`
	DiffDigest          string   `json:"diff_digest,omitempty"`
	Candidate           string   `json:"candidate"`
	Lineage             string   `json:"lineage"`
	Revision            int      `json:"revision"`
	Status              string   `json:"status"`
	Feedback            string   `json:"feedback"`
	ModelSummary        string   `json:"model_summary"`
	Error               string   `json:"error,omitempty"`
	ProtocolErrors      int      `json:"protocol_errors"`
	ToolSuccesses       int      `json:"tool_successes"`
	ToolRejections      int      `json:"tool_rejections"`
	DurationMS          int64    `json:"duration_ms"`
}
type ResearchState struct {
	Generation           *GenerationState     `json:"generation,omitempty"`
	DurationMS           int64                `json:"duration_ms,omitempty"`
	Task                 string               `json:"task"`
	Objective            string               `json:"objective"`
	Mode                 string               `json:"mode"`
	Transport            string               `json:"transport"`
	Model                string               `json:"model"`
	Status               string               `json:"status"`
	Budget               ResearchBudget       `json:"budget"`
	Requests             []ResearchRequest    `json:"requests"`
	Hypotheses           []ResearchHypothesis `json:"hypotheses"`
	Attempts             []ResearchAttempt    `json:"attempts"`
	RepairsUsed          int                  `json:"repairs_used"`
	InputBytesReserved   int                  `json:"input_bytes_reserved"`
	OutputTokensReserved int                  `json:"output_tokens_reserved"`
	StartedAt            time.Time            `json:"started_at"`
	Deadline             time.Time            `json:"deadline"`
	OrderSeed            int64                `json:"order_seed"`
	TrialOrder           []string             `json:"trial_order"`
	Error                string               `json:"error,omitempty"`
	Isolation            string               `json:"isolation"`
	TokenAccounting      string               `json:"token_accounting"`
}

func validResearchKind(kind string) bool {
	for i := 1; i <= 10; i++ {
		if kind == fmt.Sprintf("research_R%02d", i) {
			return true
		}
	}
	return false
}
