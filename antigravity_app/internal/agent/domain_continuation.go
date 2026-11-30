package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// A manually controlled operation-domain checkpoint in the EXISTING journal.
// It is not a task scheduler or automatic model fallback/continuation engine.
type DomainCheckpoint struct {
	Schema        int               `json:"schema"`
	Compatibility string            `json:"compatibility"`
	Completed     map[string]string `json:"completed"` // operation -> digest of committed host record/receipt
	Artifacts     map[string]string `json:"artifacts"` // canonical path -> current verified bytes hash
	Remaining     []string          `json:"remaining"` // visible pending steps only, never hidden reasoning
}
type DomainContinuation struct {
	Workspace     string            `json:"workspace"`
	Epoch         uint64            `json:"epoch"`
	Owner         string            `json:"owner"`
	State         string            `json:"state"`
	Deadline      time.Time         `json:"deadline"`
	Compatibility string            `json:"compatibility"`
	Checkpoint    *DomainCheckpoint `json:"checkpoint,omitempty"`
}
type DomainAttempt struct {
	mu                                      sync.Mutex
	root, dir, session, request, key, owner string
	epoch                                   uint64
	closed                                  atomic.Bool
	unlock                                  func()
}
type domainAttemptContextKey struct{}

func WithDomainAttempt(ctx context.Context, lease *DomainAttempt) context.Context {
	return context.WithValue(ctx, domainAttemptContextKey{}, lease)
}
func checkDomainAttemptScope(ctx context.Context, root, session, request string) error {
	if lease, ok := ctx.Value(domainAttemptContextKey{}).(*DomainAttempt); ok {
		if lease.session != session || lease.request != request || canonicalTarget(lease.root) != canonicalTarget(root) {
			return fmt.Errorf("DOMAIN_SCOPE_MISMATCH")
		}
		return lease.Check()
	}
	return nil
}
func checkDomainAttempt(ctx context.Context) error {
	if lease, ok := ctx.Value(domainAttemptContextKey{}).(*DomainAttempt); ok {
		return lease.Check()
	}
	return nil
}
func domainRecordDigest(rec PersistedOpRecord) string {
	raw, _ := json.Marshal(rec)
	return capabilitiesDigest(raw)
}
func capabilitiesDigest(raw []byte) string { h := sha256.Sum256(raw); return hex.EncodeToString(h[:]) }

func domainControlKey(request string) string {
	return "domain-continuation:" + capabilitiesDigest([]byte(request))
}
func validateDomainGrant(ctx context.Context, ledger persistedOpLedger, root, session, request string) error {
	controlRecord := ledger.Records[domainControlKey(request)]
	control := controlRecord.Continuation
	if control == nil && controlRecord.Tool == "domain_checkpoint_control" {
		return fmt.Errorf("DOMAIN_CONTROL_UNREADABLE")
	}
	lease, managed := ctx.Value(domainAttemptContextKey{}).(*DomainAttempt)
	if control == nil {
		if managed {
			return fmt.Errorf("DOMAIN_AUTHORITY_MISSING")
		}
		return nil
	}
	if !managed {
		return fmt.Errorf("DOMAIN_ATTEMPT_REQUIRED")
	}
	if control.Workspace != canonicalTarget(root) || lease.closed.Load() || lease.session != session || lease.request != request || canonicalTarget(lease.root) != canonicalTarget(root) || control.Owner != lease.owner || control.Epoch != lease.epoch || control.State != "ACTIVE" || time.Now().After(control.Deadline) {
		return fmt.Errorf("STALE_DOMAIN_ATTEMPT")
	}
	return nil
}
func enforceDomainAuthority(ctx context.Context, root, dir, session, request string) error {
	unlock, err := lockOperationLedger(root, dir, session)
	if err != nil {
		return err
	}
	defer unlock()
	ledger := readPersistedOpLedger(root, dir, session)
	if ledger.ReadError != nil {
		return ledger.ReadError
	}
	return validateDomainGrant(ctx, ledger, root, session, request)
}

func validateDomainCheckpoint(root, request string, ledger persistedOpLedger, cp *DomainCheckpoint, compatibility string) error {
	if cp == nil || cp.Schema != 1 || cp.Compatibility != compatibility {
		return fmt.Errorf("CHECKPOINT_INCOMPATIBLE")
	}
	for key, rec := range ledger.Records {
		if rec.RequestID != request || rec.Continuation != nil {
			continue
		}
		if rec.Status == OpStatusExecuting || rec.Status == OpStatusUnknownOutcome || rec.Status == OpStatusPrepared || rec.Status == "PENDING_EXECUTION" {
			return fmt.Errorf("RECONCILIATION_REQUIRED: %s", key)
		}
		if rec.Status == OpStatusCommitted && rec.AttemptID != "" {
			if cp.Completed[key] != domainRecordDigest(rec) {
				return fmt.Errorf("UNCHECKPOINTED_OPERATION: %s", key)
			}
			if rec.Tool != "write_file" {
				return fmt.Errorf("UNSUPPORTED_CONTINUATION_EFFECT: %s", rec.Tool)
			}
			path := extractPathArg(rec.Arguments)
			if !filepath.IsAbs(path) {
				path = filepath.Join(root, path)
			}
			path = canonicalTarget(path)
			content, ok := rec.Arguments["content"].(string)
			if !ok {
				return fmt.Errorf("CHECKPOINT_POSTCONDITION_UNAVAILABLE")
			}
			actual, data, err := diskVersion(path)
			if err != nil || string(data) != content || cp.Artifacts[path] != actual {
				return fmt.Errorf("CHECKPOINT_ARTIFACT_STALE: %s", path)
			}
		}
	}
	for key, want := range cp.Completed {
		rec, ok := ledger.Records[key]
		if !ok || rec.RequestID != request || rec.Status != OpStatusCommitted || rec.AttemptID == "" || domainRecordDigest(rec) != want {
			return fmt.Errorf("CHECKPOINT_RECEIPT_STALE: %s", key)
		}
	}
	for path, want := range cp.Artifacts {
		if err := VerifyWorkspaceTargetAtExecutionTime(root, path); err != nil {
			return err
		}
		actual, _, err := diskVersion(path)
		if err != nil || actual != want {
			return fmt.Errorf("CHECKPOINT_ARTIFACT_STALE: %s", path)
		}
	}
	return nil
}

func ClaimDomainAttempt(root, dir, session, request, compatibility string, resume bool, ttl time.Duration) (*DomainAttempt, error) {
	if root == "" || session == "" || request == "" || compatibility == "" || ttl <= 0 || ttl > 15*time.Minute {
		return nil, fmt.Errorf("invalid bounded domain claim")
	}
	key := domainControlKey(request)
	unlock, err := lockLiveOperation(root, dir, session, key)
	if err != nil {
		return nil, err
	}
	retained := false
	defer func() {
		if !retained {
			unlock()
		}
	}()
	unlockLedger, err := lockOperationLedger(root, dir, session)
	if err != nil {
		return nil, err
	}
	defer unlockLedger()
	ledger := readPersistedOpLedger(root, dir, session)
	if ledger.ReadError != nil {
		return nil, ledger.ReadError
	}
	rec := ledger.Records[key]
	epoch := uint64(1)
	var cp *DomainCheckpoint
	if rec.Tool == "domain_checkpoint_control" && rec.Continuation == nil {
		return nil, fmt.Errorf("DOMAIN_CONTROL_UNREADABLE")
	}
	if previous := rec.Continuation; previous != nil {
		if previous.Workspace != canonicalTarget(root) {
			return nil, fmt.Errorf("DOMAIN_NAMESPACE_MISMATCH")
		}
		if !resume {
			return nil, fmt.Errorf("DUPLICATE_DOMAIN_CLAIM")
		}
		if previous.State == "CANCELED" {
			return nil, fmt.Errorf("DOMAIN_CANCELED")
		}
		if previous.State != "WAITING" {
			return nil, fmt.Errorf("DOMAIN_INTERRUPTED_UNKNOWN: reconcile and prepare a verified handoff first")
		}
		if err := validateDomainCheckpoint(root, request, ledger, previous.Checkpoint, compatibility); err != nil {
			return nil, err
		}
		epoch = previous.Epoch + 1
		cp = previous.Checkpoint
	} else if resume {
		return nil, fmt.Errorf("NO_DURABLE_CHECKPOINT")
	}
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	owner := hex.EncodeToString(nonce[:])
	rec.RequestID, rec.OperationID, rec.OpKey, rec.Tool, rec.Status = request, key, key, "domain_checkpoint_control", OpStatusCommitted
	rec.ResultSummary = "DOMAIN_CONTROL_V1"
	rec.Continuation = &DomainContinuation{Workspace: canonicalTarget(root), Epoch: epoch, Owner: owner, State: "ACTIVE", Deadline: time.Now().Add(ttl), Compatibility: compatibility, Checkpoint: cp}
	ledger.Records[key] = rec
	if err := writePersistedOpLedger(root, dir, session, ledger); err != nil {
		return nil, err
	}
	retained = true
	return &DomainAttempt{root: root, dir: dir, session: session, request: request, key: key, owner: owner, epoch: epoch, unlock: unlock}, nil
}
func (a *DomainAttempt) withRecord(allowWaiting bool, fn func(*persistedOpLedger, *PersistedOpRecord) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed.Load() {
		return fmt.Errorf("STALE_DOMAIN_ATTEMPT")
	}
	unlock, err := lockOperationLedger(a.root, a.dir, a.session)
	if err != nil {
		return err
	}
	defer unlock()
	ledger := readPersistedOpLedger(a.root, a.dir, a.session)
	if ledger.ReadError != nil {
		return ledger.ReadError
	}
	rec := ledger.Records[a.key]
	state := rec.Continuation
	if state == nil || state.Epoch != a.epoch || state.Owner != a.owner || (state.State != "ACTIVE" && !(allowWaiting && state.State == "WAITING")) || time.Now().After(state.Deadline) {
		return fmt.Errorf("STALE_DOMAIN_ATTEMPT")
	}
	if err := fn(&ledger, &rec); err != nil {
		return err
	}
	return nil
}
func (a *DomainAttempt) Check() error {
	return a.withRecord(false, func(*persistedOpLedger, *PersistedOpRecord) error { return nil })
}
func (a *DomainAttempt) Checkpoint() (DomainCheckpoint, error) {
	var cp DomainCheckpoint
	err := a.withRecord(false, func(ledger *persistedOpLedger, rec *PersistedOpRecord) error {
		if err := validateDomainCheckpoint(a.root, a.request, *ledger, rec.Continuation.Checkpoint, rec.Continuation.Compatibility); err != nil {
			return err
		}
		raw, _ := json.Marshal(rec.Continuation.Checkpoint)
		return json.Unmarshal(raw, &cp)
	})
	return cp, err
}
func (a *DomainAttempt) PrepareHandoff(remaining, artifacts []string, compatibility string) error {
	if len(remaining) > 64 || len(artifacts) > 64 {
		return fmt.Errorf("checkpoint capacity exceeded")
	}
	for _, s := range remaining {
		if len(s) > 2048 {
			return fmt.Errorf("pending step too large")
		}
	}
	return a.withRecord(false, func(ledger *persistedOpLedger, rec *PersistedOpRecord) error {
		if rec.Continuation.Compatibility != compatibility {
			return fmt.Errorf("CHECKPOINT_INCOMPATIBLE")
		}
		cp := &DomainCheckpoint{Schema: 1, Compatibility: compatibility, Completed: map[string]string{}, Artifacts: map[string]string{}, Remaining: append([]string(nil), remaining...)}
		for key, r := range ledger.Records {
			if r.RequestID == a.request && r.Continuation == nil && r.Status == OpStatusCommitted && r.AttemptID != "" {
				cp.Completed[key] = domainRecordDigest(r)
			}
		}
		for _, path := range artifacts {
			if !filepath.IsAbs(path) {
				path = filepath.Join(a.root, path)
			}
			if err := VerifyWorkspaceTargetAtExecutionTime(a.root, path); err != nil {
				return err
			}
			version, _, err := diskVersion(path)
			if err != nil {
				return err
			}
			cp.Artifacts[canonicalTarget(path)] = version
		}
		if err := validateDomainCheckpoint(a.root, a.request, *ledger, cp, compatibility); err != nil {
			return err
		}
		rec.Continuation.State = "WAITING"
		rec.Continuation.Checkpoint = cp
		ledger.Records[a.key] = *rec
		return writePersistedOpLedger(a.root, a.dir, a.session, *ledger)
	})
}
func (a *DomainAttempt) Cancel() error {
	return a.withRecord(true, func(ledger *persistedOpLedger, rec *PersistedOpRecord) error {
		rec.Continuation.State = "CANCELED"
		rec.Continuation.Epoch++
		ledger.Records[a.key] = *rec
		return writePersistedOpLedger(a.root, a.dir, a.session, *ledger)
	})
}
func (a *DomainAttempt) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.closed.Load() {
		a.closed.Store(true)
		a.unlock()
	}
}
