package skills

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPhase7_2_ArchitectRepro_1_IncompleteEvidenceBinding(t *testing.T) {
	root := t.TempDir()
	cur := NewCurator(root)

	err := cur.StageCandidate(
		"repro-binding",
		"Skill for evidence binding verification",
		[]string{"Step 1: run verification"},
		[]string{"Pitfall 1: skip workspace"},
		SkillProvenance{
			TaskID:       "task-src-1",
			Workspace:    filepath.Join(root, "ws-alpha"),
			EvidenceRefs: []string{"ev-stage-1"},
		},
	)
	if err != nil {
		t.Fatalf("StageCandidate failed: %v", err)
	}
	ver, hash, _, ok := cur.SkillMetadata("repro-binding")
	if !ok {
		t.Fatalf("expected skill metadata")
	}

	// Subcase A: empty Workspace + mismatched EvidenceRef + empty TaskID + RegressionChecked=false
	err = cur.VerifyAndActivate("repro-binding", SkillVerificationReport{
		Passed:            true,
		OracleDigest:      "sha256:oracle-1",
		EvidenceRefs:      []string{"exp_requested_ref"},
		RegressionChecked: false,
	}, func(ref string) (ResolvedSkillEvidence, error) {
		return ResolvedSkillEvidence{
			EvidenceRef:       "unrelated_other_ref",
			Workspace:         "",
			TaskID:            "",
			SkillName:         "repro-binding",
			SkillVersion:      ver,
			ContentSHA256:     hash,
			OracleDigest:      "sha256:oracle-1",
			OraclePassed:      true,
			RegressionChecked: false,
			VerifierSource:    "experiment_lab",
		}, nil
	})
	if err == nil {
		t.Fatalf("PRE-FIX BUG REPRODUCED: VerifyAndActivate accepted evidence with empty Workspace, mismatched EvidenceRef, empty TaskID, and RegressionChecked=false")
	}
	if st, _ := cur.SkillState("repro-binding"); st != SkillStateCandidate {
		t.Fatalf("expected skill to remain candidate, got %q", st)
	}
}

func TestPhase7_2_ArchitectRepro_2_AppendBypass(t *testing.T) {
	root := t.TempDir()
	cur := NewCurator(root)
	ws := filepath.Join(root, "ws-append")

	err := cur.StageCandidate(
		"repro-append",
		"Skill for append invalidation",
		[]string{"Step 1: verified rule"},
		nil,
		SkillProvenance{
			TaskID:       "task-append-1",
			Workspace:    ws,
			EvidenceRefs: []string{"ev-append-1"},
		},
	)
	if err != nil {
		t.Fatalf("StageCandidate failed: %v", err)
	}
	ver, hash, _, _ := cur.SkillMetadata("repro-append")
	err = cur.VerifyAndActivate("repro-append", SkillVerificationReport{
		Passed:            true,
		OracleDigest:      "sha256:oracle-append",
		EvidenceRefs:      []string{"exp_append_1"},
		RegressionChecked: true,
	}, func(ref string) (ResolvedSkillEvidence, error) {
		return ResolvedSkillEvidence{
			EvidenceRef:       ref,
			Workspace:         ws,
			TaskID:            "task-append-1",
			SkillName:         "repro-append",
			SkillVersion:      ver,
			ContentSHA256:     hash,
			OracleDigest:      "sha256:oracle-append",
			OraclePassed:      true,
			RegressionChecked: true,
			VerificationTier:  VerificationTierSkillExecution,
			SkillUsageVerified: true,
			VerifierSource:    "experiment_lab",
		}, nil
	})
	if err != nil {
		t.Fatalf("initial VerifyAndActivate failed: %v", err)
	}

	// Mutate active skill via Manage("append")
	if err := cur.Manage("append", "repro-append", "Unverified appended rule", ""); err != nil {
		t.Fatalf("Manage(append) failed: %v", err)
	}
	st, _ := cur.SkillState("repro-append")
	if st != SkillStateCandidate {
		t.Fatalf("PRE-FIX BUG REPRODUCED: Manage(append) kept skill in state %q instead of demoting to candidate", st)
	}
	if active, _ := IsSkillActiveForExecution(root, "repro-append"); active {
		t.Fatalf("PRE-FIX BUG REPRODUCED: appended skill remained active for execution")
	}
	for _, s := range CatalogForTools(nil, nil, root) {
		if s.Name == "repro-append" {
			t.Fatalf("PRE-FIX BUG REPRODUCED: appended skill still advertised in CatalogForTools")
		}
	}
}

func TestPhase7_2_ArchitectRepro_3_DeletedCuratorJSONBypass(t *testing.T) {
	root := t.TempDir()
	cur := NewCurator(root)

	err := cur.StageCandidate(
		"repro-deleted-meta",
		"Candidate skill whose .curator.json will be deleted",
		[]string{"Step 1: unverified"},
		nil,
		SkillProvenance{
			TaskID:       "task-del-1",
			Workspace:    filepath.Join(root, "ws-del"),
			EvidenceRefs: []string{"ev-del-1"},
		},
	)
	if err != nil {
		t.Fatalf("StageCandidate failed: %v", err)
	}

	// Delete .curator.json
	if err := os.Remove(filepath.Join(root, ".curator.json")); err != nil {
		t.Fatalf("remove .curator.json: %v", err)
	}

	if active, reason := IsSkillActiveForExecution(root, "repro-deleted-meta"); active {
		t.Fatalf("PRE-FIX BUG REPRODUCED: deleting .curator.json allowed candidate skill to be active for execution (reason=%s)", reason)
	}
	for _, s := range CatalogForTools(nil, nil, root) {
		if s.Name == "repro-deleted-meta" {
			t.Fatalf("PRE-FIX BUG REPRODUCED: deleting .curator.json exposed candidate skill in CatalogForTools")
		}
	}
}

func TestPhase7_2_ArchitectRepro_4_ArchiveRestoreCandidateBypass(t *testing.T) {
	root := t.TempDir()
	cur := NewCurator(root)

	err := cur.StageCandidate(
		"repro-archive-restore",
		"Unverified candidate skill archived then restored",
		[]string{"Step 1: unverified"},
		nil,
		SkillProvenance{
			TaskID:       "task-arch-1",
			Workspace:    filepath.Join(root, "ws-arch"),
			EvidenceRefs: []string{"ev-arch-1"},
		},
	)
	if err != nil {
		t.Fatalf("StageCandidate failed: %v", err)
	}
	if err := cur.Manage("archive", "repro-archive-restore", "", ""); err != nil {
		t.Fatalf("archive failed: %v", err)
	}
	if err := cur.Manage("restore", "repro-archive-restore", "", ""); err != nil {
		t.Fatalf("restore failed: %v", err)
	}

	st, _ := cur.SkillState("repro-archive-restore")
	if st == SkillStateActive {
		t.Fatalf("PRE-FIX BUG REPRODUCED: archive->restore promoted unverified candidate to state %q", st)
	}
	if active, _ := IsSkillActiveForExecution(root, "repro-archive-restore"); active {
		t.Fatalf("PRE-FIX BUG REPRODUCED: archive->restore made unverified candidate active for execution")
	}
	for _, s := range CatalogForTools(nil, nil, root) {
		if s.Name == "repro-archive-restore" {
			t.Fatalf("PRE-FIX BUG REPRODUCED: archive->restore exposed unverified candidate in CatalogForTools")
		}
	}
}
