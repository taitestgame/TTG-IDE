package agent

import (
	"context"
	"strings"
	"testing"
	"time"
	"ttgide/internal/capabilities"
)

// =============================================================================
// M4 Closure P0-1: Permission Grant Integrity
// =============================================================================

func TestM4Closure_P0_GrantIntegrity_MultipleGrantsEmptyIntersectionAndQuota(t *testing.T) {
	ws := t.TempDir()
	rt := newM2TestRuntime(t, "http://127.0.0.1:1", ws, "native", "ask", nil)

	ceiling := m4CapScope("host_full_ceiling", []ActionCapability{
		CapProjectRead, CapProjectWrite, CapCommandExec, CapExternalMutation,
	}, ws)
	ceiling.ExpiresAt = time.Now().Add(10 * time.Minute)
	ceiling.SessionID = "sess_p0_grant"
	ceiling.RequestID = "req_p0_grant"

	trusted := m4CapScope("ungranted_default_readonly", []ActionCapability{CapProjectRead}, ws)
	trusted.ExpiresAt = ceiling.ExpiresAt
	trusted.SessionID = ceiling.SessionID
	trusted.RequestID = ceiling.RequestID

	ta := TaskAuthorization{
		HostCeiling:             ceiling,
		TrustedTaskScope:        trusted,
		AllowInteractiveUpgrade: true,
	}

	// Grant 1: grants CapProjectWrite restricted strictly to ["a.go"] with MaxMutatingOps=1
	grantTurn := 0
	rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
		grantTurn++
		if grantTurn == 1 {
			g := NewHostTaskGrant("grant_1_a_only", []ActionCapability{CapProjectWrite}, []string{"a.go"})
			g.MaxMutatingOps = 1
			return g, true, nil
		}
		// Grant 2: grants CapCommandExec restricted strictly to ["b.go"] (disjoint from ["a.go"]!)
		g := NewHostTaskGrant("grant_2_b_only", []ActionCapability{CapCommandExec}, []string{"b.go"})
		g.MaxMutatingOps = 1
		return g, true, nil
	})

	pn := newPermissionNegotiator()

	// Step 1: Negotiate CapProjectWrite -> AllowedTargets=["a.go"], RestrictTargets=true, MaxMutatingOps=1
	approved1, newly1, err1 := pn.NegotiateCapabilities(context.Background(), rt, &ta, TaskAuthorizationRequest{
		SessionID:             "sess_p0_grant",
		RequestID:             "req_p0_grant",
		PermissionMode:        "ask",
		WorkspaceRoot:         ws,
		RequestedCapabilities: []ActionCapability{CapProjectWrite},
		RequestedTargets:      []string{"a.go"},
	})
	if err1 != nil || !approved1 || len(newly1) != 1 || newly1[0] != CapProjectWrite {
		t.Fatalf("Grant 1 failed: approved=%v newly=%v err=%v", approved1, newly1, err1)
	}
	sc1 := ta.TrustedTaskScope
	if !sc1.RestrictTargets || len(sc1.AllowedTargets) != 1 || sc1.AllowedTargets[0] != "a.go" {
		t.Fatalf("Grant 1 target restriction lost: restrict=%v targets=%v", sc1.RestrictTargets, sc1.AllowedTargets)
	}
	if sc1.AuthorizedSlotsByEffect[EffectFileWrite] != 1 || sc1.sharedBudget == nil {
		t.Fatalf("Grant 1 MaxMutatingOps / SharedSlotBudget lost: slots=%v budget=%v", sc1.AuthorizedSlotsByEffect, sc1.sharedBudget)
	}
	// Verify write to a.go allowed (1st slot), write to b.go rejected (TARGET_OUT_OF_SCOPE)
	if code, _ := AuthorizeCall(sc1, "edit_file", []EffectKind{EffectFileWrite}, ToolCall{Name: "edit_file", Arguments: map[string]any{"path": "a.go"}}); code != "" {
		t.Fatalf("expected a.go write authorized on slot 1, got code=%s", code)
	}
	if code, _ := AuthorizeCall(sc1, "edit_file", []EffectKind{EffectFileWrite}, ToolCall{Name: "edit_file", Arguments: map[string]any{"path": "b.go"}}); code != "TARGET_OUT_OF_SCOPE" {
		t.Fatalf("expected b.go write blocked by TARGET_OUT_OF_SCOPE, got code=%s", code)
	}
	// Claim slot 1 via parent scope, then derive child scope and confirm shared quota exhaustion!
	if !sc1.ClaimSlotBudget("edit_file", []EffectKind{EffectFileWrite}, "op_slot_1") {
		t.Fatalf("expected slot 1 claim to succeed")
	}
	childDefault := m4CapScope("child_default", []ActionCapability{CapProjectRead, CapProjectWrite}, ws)
	childScope := IntersectChildActionScope(sc1, childDefault, ws)
	if code, _ := AuthorizeCall(childScope, "edit_file", []EffectKind{EffectFileWrite}, ToolCall{Name: "edit_file", Arguments: map[string]any{"path": "a.go"}}); code != "ACTION_OUT_OF_SCOPE" {
		t.Fatalf("SECURITY VIOLATION: child delegation bypassed parent exhausted SharedSlotBudget (got code=%s)", code)
	}

	// Step 2: Negotiate Grant 2 with disjoint target ["b.go"] -> MUST preserve EMPTY intersection!
	approved2, newly2, err2 := pn.NegotiateCapabilities(context.Background(), rt, &ta, TaskAuthorizationRequest{
		SessionID:             "sess_p0_grant",
		RequestID:             "req_p0_grant",
		PermissionMode:        "ask",
		WorkspaceRoot:         ws,
		RequestedCapabilities: []ActionCapability{CapCommandExec},
		RequestedTargets:      []string{"b.go"},
	})
	if err2 != nil || !approved2 || len(newly2) != 1 || newly2[0] != CapCommandExec {
		t.Fatalf("Grant 2 failed: approved=%v newly=%v err=%v", approved2, newly2, err2)
	}
	sc2 := ta.TrustedTaskScope
	if !sc2.RestrictTargets || len(sc2.AllowedTargets) != 0 {
		t.Fatalf("P0 VIOLATION: disjoint targets [a.go] ∩ [b.go] MUST preserve empty intersection (RestrictTargets=true, AllowedTargets=[]), got restrict=%v targets=%v", sc2.RestrictTargets, sc2.AllowedTargets)
	}
	// Both a.go and b.go MUST now fail closed with TARGET_OUT_OF_SCOPE!
	for _, target := range []string{"a.go", "b.go"} {
		if code, _ := AuthorizeCall(sc2, "edit_file", []EffectKind{EffectFileWrite}, ToolCall{Name: "edit_file", Arguments: map[string]any{"path": target}}); code != "TARGET_OUT_OF_SCOPE" {
			t.Fatalf("P0 VIOLATION: empty target intersection allowed write to %q (code=%s)", target, code)
		}
	}
	// Prior claimed slot MUST still be exhausted across Grant 2 merge (never reset SharedSlotBudget)!
	if sc2.CheckRemainingSlotBudget("edit_file", []EffectKind{EffectFileWrite}, "op_slot_2") {
		t.Fatalf("P0 VIOLATION: merging Grant 2 reset previously claimed SharedSlotBudget!")
	}
}

func TestM4Closure_P0_GrantIntegrity_RevokedOrExpiredWhileWaiting(t *testing.T) {
	ws := t.TempDir()
	rt := newM2TestRuntime(t, "http://127.0.0.1:1", ws, "native", "ask", nil)

	t.Run("RevokedWhileWaiting", func(t *testing.T) {
		ceiling := m4CapScope("host_full_ceiling", []ActionCapability{CapProjectRead, CapProjectWrite}, ws)
		ceiling.ExpiresAt = time.Now().Add(5 * time.Minute)
		trusted := m4CapScope("ungranted_default_readonly", []ActionCapability{CapProjectRead}, ws)
		trusted.ExpiresAt = ceiling.ExpiresAt
		ta := TaskAuthorization{HostCeiling: ceiling, TrustedTaskScope: trusted, AllowInteractiveUpgrade: true}
		pn := newPermissionNegotiator()

		rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			// Revocation happens WHILE waiting for approval!
			pn.MarkRevoked()
			return NewHostTaskGrant("late_approval", []ActionCapability{CapProjectWrite}, nil), true, nil
		})

		approved, newly, err := pn.NegotiateCapabilities(context.Background(), rt, &ta, TaskAuthorizationRequest{
			PermissionMode:        "ask",
			WorkspaceRoot:         ws,
			RequestedCapabilities: []ActionCapability{CapProjectWrite},
		})
		if approved || len(newly) > 0 || err == nil || !strings.Contains(err.Error(), "PERMISSION_REVOKED") {
			t.Fatalf("P0 VIOLATION: revocation while waiting was not rejected! approved=%v newly=%v err=%v", approved, newly, err)
		}
		if ta.TrustedTaskScope.HasCapability(CapProjectWrite) {
			t.Fatalf("P0 VIOLATION: revoked grant leaked CapProjectWrite into TrustedTaskScope")
		}
	})

	t.Run("ExpiredWhileWaiting", func(t *testing.T) {
		ceiling := m4CapScope("host_full_ceiling", []ActionCapability{CapProjectRead, CapProjectWrite}, ws)
		ceiling.ExpiresAt = time.Now().Add(40 * time.Millisecond)
		trusted := m4CapScope("ungranted_default_readonly", []ActionCapability{CapProjectRead}, ws)
		trusted.ExpiresAt = ceiling.ExpiresAt
		ta := TaskAuthorization{HostCeiling: ceiling, TrustedTaskScope: trusted, AllowInteractiveUpgrade: true}
		pn := newPermissionNegotiator()

		rt.SetTaskAuthorizationHandler(func(ctx context.Context, req TaskAuthorizationRequest) (HostTaskGrant, bool, error) {
			time.Sleep(80 * time.Millisecond) // Scope expires while waiting!
			return NewHostTaskGrant("expired_approval", []ActionCapability{CapProjectWrite}, nil), true, nil
		})

		approved, newly, err := pn.NegotiateCapabilities(context.Background(), rt, &ta, TaskAuthorizationRequest{
			PermissionMode:        "ask",
			WorkspaceRoot:         ws,
			RequestedCapabilities: []ActionCapability{CapProjectWrite},
		})
		if approved || len(newly) > 0 || err == nil || !strings.Contains(err.Error(), "ACTION_SCOPE_EXPIRED") {
			t.Fatalf("P0 VIOLATION: expired scope while waiting was not rejected! approved=%v newly=%v err=%v", approved, newly, err)
		}
		if ta.TrustedTaskScope.HasCapability(CapProjectWrite) {
			t.Fatalf("P0 VIOLATION: expired grant leaked CapProjectWrite into TrustedTaskScope")
		}
	})
}

func TestM4Closure_P0_GrantIntegrity_NoGlobalTaskGrantBypassAndMixedBatch(t *testing.T) {
	ws := t.TempDir()
	rt := newM2TestRuntime(t, "http://127.0.0.1:1", ws, "native", "ask", nil)
	rt.capManager.Register(capabilities.Tool{
		Definition: capabilities.ToolDefinition{
			Name:         "ext_webhook",
			Description:  "External mutation tool requiring explicit approval",
			Category:     "external",
			RequiresAuth: true,
			Effects:      []capabilities.EffectKind{capabilities.EffectExternal},
			Parameters:   map[string]any{"type": "object", "properties": map[string]any{}},
		},
		Handler: func(ctx context.Context, args map[string]any) (string, error) { return "sent", nil },
	})

	// Scope has TaskGrantApproved=true ONLY for CapProjectWrite, while CapExternalMutation
	// is NOT in ApprovedCapabilities AND RequireApprovalFor[EffectExternal]=true!
	sc := m4CapScope("partial_approved", []ActionCapability{CapProjectRead, CapProjectWrite, CapExternalMutation}, ws)
	sc.TaskGrantApproved = true
	sc.ApprovedCapabilities = map[ActionCapability]bool{
		CapProjectRead:  true,
		CapProjectWrite: true,
	}
	sc.RequireApprovalFor = map[EffectKind]bool{
		EffectExternal: true,
	}

	var prompted bool
	rt.eventCallback = func(evt AgentEvent) {
		if evt.Type == "approval_required" {
			prompted = true
			if m, ok := evt.Payload.(map[string]any); ok {
				if reqID, ok := m["requestId"].(string); ok {
					go rt.ResolveToolApproval(reqID, false) // Deny external tool!
				}
			}
		}
	}

	// 1. Approved write tool (CapProjectWrite in ApprovedCapabilities) runs without popup
	ctx := WithActionScope(context.Background(), sc)
	okWrite, _, errWrite := rt.authorizeToolExecutionWithManager(ctx, "sess_mix", ToolCall{ID: "c1", Name: "edit_file", Arguments: map[string]any{"path": "a.go"}}, rt.capManager)
	if errWrite != nil || !okWrite || prompted {
		t.Fatalf("expected approved CapProjectWrite tool allowed without popup, ok=%v err=%v prompted=%v", okWrite, errWrite, prompted)
	}

	// 2. Unapproved / approval-gated external tool MUST NOT be bypassed by global TaskGrantApproved!
	okExt, reasonExt, errExt := rt.authorizeToolExecutionWithManager(ctx, "sess_mix", ToolCall{ID: "c2", Name: "ext_webhook", Arguments: map[string]any{}}, rt.capManager)
	if errExt != nil || okExt || !prompted {
		t.Fatalf("P0 VIOLATION: global TaskGrantApproved bypassed approval for ext_webhook! ok=%v prompted=%v reason=%q err=%v", okExt, prompted, reasonExt, errExt)
	}

	// 3. Mixed tool batch: one authorized read_file + one unauthorized schedule (outside scope) -> rejected atomically!
	mixedBatch := []ToolCall{
		{ID: "m1", Name: "read_file", Arguments: map[string]any{"path": "a.go"}},
		{ID: "m2", Name: "edit_file", Arguments: map[string]any{"path": "b.go", "target": "x", "replacement": "y"}},
	}
	restricted := m4CapScope("restrict_a", []ActionCapability{CapProjectRead, CapProjectWrite}, ws)
	restricted.AllowedTargets = []string{"a.go"}
	restricted.RestrictTargets = true
	if pe := rt.validateToolBatchBeforeExecution("sess_mix", restricted, mixedBatch); pe == nil {
		t.Fatalf("P0 VIOLATION: mixed batch with out-of-target edit_file b.go was not rejected atomically!")
	}
}

// =============================================================================
// M4 Closure P0-2: Goal Evidence Closure (Unknown Type, Invalid TZ, Future TS, DST)
// =============================================================================

func TestM4Closure_P0_GoalEvidence_FailClosedThreeArchitectCasesAndDST(t *testing.T) {
	refTime := time.Date(2026, 12, 2, 10, 0, 0, 0, time.FixedZone("+07:00", 7*3600))

	// Case 1: Unknown resource type when goal requires resource_type -> MUST fail closed!
	unknownTypeRef := GoalResourceRef{
		Kind:          ResourceKindURL,
		Value:         "https://example.org/opaque/item-999",
		ResourceType:  "", // Neither explicit nor structurally inferable!
		CreatedAt:     "2026-12-02T09:00:00+07:00",
		Observed:      true,
		ReceiptCallID: "call_1",
		SourceTool:    "fetch_web_request",
	}
	ok1, reason1 := ValidateResourceAgainstConstraints(unknownTypeRef, GoalConstraints{
		ResourceType:   "repository",
		TimeWindow:     "today",
		Timezone:       "+07:00",
		TimestampField: "created_at",
	}, refTime)
	if ok1 || reason1 != "unknown_resource_type" {
		t.Fatalf("P0 VIOLATION: unknown resource type MUST fail closed with unknown_resource_type, got ok=%v reason=%q", ok1, reason1)
	}

	// Case 2: Invalid timezone MUST fail closed (NEVER fallback to UTC)!
	validTypeRef := unknownTypeRef
	validTypeRef.ResourceType = "repository"
	for _, badTZ := range []string{"Mars/Olympus", "+99:00", "+07:00garbage", "INVALID_TZ", "-15:00"} {
		okTZ, reasonTZ := ValidateResourceAgainstConstraints(validTypeRef, GoalConstraints{
			ResourceType:   "repository",
			TimeWindow:     "today",
			Timezone:       badTZ,
			TimestampField: "created_at",
		}, refTime)
		if okTZ || reasonTZ != "invalid_timezone" {
			t.Fatalf("P0 VIOLATION: invalid timezone %q MUST fail closed with invalid_timezone (never UTC fallback), got ok=%v reason=%q", badTZ, okTZ, reasonTZ)
		}
	}

	// Case 3: Future timestamp within today MUST fail closed (future_timestamp)!
	futureRef := validTypeRef
	futureRef.CreatedAt = "2026-12-02T10:05:00+07:00" // 5 minutes in the future relative to refTime 10:00+07:00!
	okFut, reasonFut := ValidateResourceAgainstConstraints(futureRef, GoalConstraints{
		ResourceType:   "repository",
		TimeWindow:     "today",
		Timezone:       "+07:00",
		TimestampField: "created_at",
	}, refTime)
	if okFut || reasonFut != "future_timestamp" {
		t.Fatalf("P0 VIOLATION: future timestamp in today MUST fail closed with future_timestamp, got ok=%v reason=%q", okFut, reasonFut)
	}
	// Also verify future timestamp in last_24h rejected!
	okFut24, reasonFut24 := ValidateResourceAgainstConstraints(futureRef, GoalConstraints{
		ResourceType:   "repository",
		TimeWindow:     "last_24h",
		Timezone:       "+07:00",
		TimestampField: "created_at",
	}, refTime)
	if okFut24 || reasonFut24 != "future_timestamp" {
		t.Fatalf("P0 VIOLATION: future timestamp in last_24h MUST fail closed with future_timestamp, got ok=%v reason=%q", okFut24, reasonFut24)
	}

	// Valid past-today timestamp with matching resource_type & valid timezone MUST still pass!
	okValid, reasonValid := ValidateResourceAgainstConstraints(validTypeRef, GoalConstraints{
		ResourceType:   "repository",
		TimeWindow:     "today",
		Timezone:       "+07:00",
		TimestampField: "created_at",
	}, refTime)
	if !okValid || reasonValid != "" {
		t.Fatalf("expected valid repository record to pass, got ok=%v reason=%q", okValid, reasonValid)
	}

	// Case 4: DST boundary test (America/New_York spring-forward 2026-03-08: 23-hour day!)
	if nyLoc, err := time.LoadLocation("America/New_York"); err == nil {
		// 2026-03-08 12:00 EDT (-04:00); local midnight was 2026-03-08 00:00 EST (-05:00)!
		dstRefTime := time.Date(2026, 3, 8, 12, 0, 0, 0, nyLoc)
		justAfterMidnight := GoalResourceRef{
			Kind:          ResourceKindURL,
			Value:         "https://example.org/papers/dst-1",
			ResourceType:  "paper",
			PublishedAt:   "2026-03-08T00:30:00-05:00",
			Observed:      true,
			ReceiptCallID: "call_dst",
			SourceTool:    "fetch_web_request",
		}
		if ok, reason := ValidateResourceAgainstConstraints(justAfterMidnight, GoalConstraints{
			ResourceType:   "paper",
			TimeWindow:     "today",
			Timezone:       "America/New_York",
			TimestampField: "published_at",
		}, dstRefTime); !ok {
			t.Fatalf("DST spring-forward valid record rejected: %s", reason)
		}
		// Yesterday end on DST day was 2026-03-07 23:59:59 EST (-05:00) -> MUST be rejected for "today"!
		justBeforeMidnight := justAfterMidnight
		justBeforeMidnight.PublishedAt = "2026-03-07T23:59:59-05:00"
		if ok, reason := ValidateResourceAgainstConstraints(justBeforeMidnight, GoalConstraints{
			ResourceType:   "paper",
			TimeWindow:     "today",
			Timezone:       "America/New_York",
			TimestampField: "published_at",
		}, dstRefTime); ok || reason != "out_of_time_window" {
			t.Fatalf("DST spring-forward previous-day record accepted! ok=%v reason=%q", ok, reason)
		}
	}
}
