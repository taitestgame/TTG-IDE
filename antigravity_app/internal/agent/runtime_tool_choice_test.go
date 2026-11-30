package agent

import (
	"testing"

	"ttgide/internal/agent/ertb"
)

func TestPhase09C_ShouldRequireNativeToolChoice(t *testing.T) {
	tests := []struct {
		name                     string
		transport                string
		reqOutputMode            ertb.OutputMode
		requirePlanTool          bool
		actionRequired           bool
		hasTurnEvidence          bool
		evidenceReady            bool
		allowProseAfterDuplicate bool
		want                     bool
	}{
		{
			name:            "planning_always_requires_tool",
			transport:       "native",
			reqOutputMode:   ertb.OutputToolDirective,
			requirePlanTool: true,
			want:            true,
		},
		{
			name:            "ertb_text_transport_never_forces_native_tool_choice",
			transport:       "text",
			reqOutputMode:   ertb.OutputToolDirective,
			actionRequired:  true,
			hasTurnEvidence: false,
			want:            false,
		},
		{
			name:            "native_turn1_action_required_without_evidence_requires_tool",
			transport:       "native",
			reqOutputMode:   ertb.OutputModeAuto,
			actionRequired:  true,
			hasTurnEvidence: false,
			want:            true,
		},
		{
			name:                     "duplicate_action_nudge_relaxes_to_auto_so_model_can_return_final_answer",
			transport:                "native",
			reqOutputMode:            ertb.OutputToolDirective,
			actionRequired:           true,
			hasTurnEvidence:          false,
			evidenceReady:            false,
			allowProseAfterDuplicate: true,
			want:                     false,
		},
		{
			name:            "evidence_ready_for_synthesis_relaxes_to_auto",
			transport:       "native",
			reqOutputMode:   ertb.OutputModeAuto,
			actionRequired:  true,
			hasTurnEvidence: false,
			evidenceReady:   true,
			want:            false,
		},
		{
			name:            "native_with_verified_evidence_in_auto_mode_stays_auto",
			transport:       "native",
			reqOutputMode:   ertb.OutputModeAuto,
			actionRequired:  true,
			hasTurnEvidence: true,
			want:            false,
		},
		{
			name:            "native_protocol_recovery_without_evidence_or_duplicate_nudge_requires_tool",
			transport:       "native",
			reqOutputMode:   ertb.OutputToolDirective,
			actionRequired:  true,
			hasTurnEvidence: false,
			want:            true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldRequireNativeToolChoice(
				tc.transport,
				tc.reqOutputMode,
				tc.requirePlanTool,
				tc.actionRequired,
				tc.hasTurnEvidence,
				tc.evidenceReady,
				tc.allowProseAfterDuplicate,
			)
			if got != tc.want {
				t.Fatalf("shouldRequireNativeToolChoice(%+v) = %v, want %v", tc, got, tc.want)
			}
		})
	}
}
