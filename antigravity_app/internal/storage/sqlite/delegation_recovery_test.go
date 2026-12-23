package sqlite

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDelegationRecoveryExactlyOnce(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "fixture.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if db != nil {
			db.Close()
		}
	}()
	if err = db.SaveSession("parent", "chat", root); err != nil {
		t.Fatal(err)
	}
	claim := func(args string) (IDEDelegation, bool, error) {
		return db.ClaimIDEDelegation(root, "parent", "turn", "op", map[string]any{"input": args}, "fixture")
	}
	rec, newTask, err := claim("a")
	if err != nil || !newTask || rec.State != "DISPATCHING" {
		t.Fatalf("claim: %v %v", rec, err)
	}
	reopen := func() {
		if e := db.Close(); e != nil {
			t.Fatal(e)
		}
		db, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	reopen()
	if r, fresh, e := claim("a"); e != nil || fresh || r.Child != rec.Child {
		t.Fatalf("dispatched twice: %v %v", r, e)
	}
	if _, _, e := claim("different"); e == nil {
		t.Fatal("changed arguments were accepted")
	}
	if _, e := db.GetIDEDelegationByChild(t.TempDir(), rec.Child); e == nil {
		t.Fatal("child crossed workspace")
	}
	if e := db.SetIDEDelegationRunning(rec.Child); e != nil {
		t.Fatal(e)
	}
	reopen()
	if rows, e := db.ListRunningIDEDelegations(root, "parent"); e != nil || len(rows) != 1 || rows[0].Child != rec.Child {
		t.Fatal(rows, e)
	}
	const report = `{"summary":"verified-fixture","details":"internal-marker"}`
	type delivery struct {
		fresh bool
		err   error
	}
	results := make(chan delivery, 8)
	for i := 0; i < cap(results); i++ {
		go func() {
			fresh, e := db.FinishIDEDelegationObserved(rec.Child, "SUCCEEDED", report)
			results <- delivery{fresh, e}
		}()
	}
	n := 0
	for i := 0; i < cap(results); i++ {
		r := <-results
		if r.err != nil {
			t.Error(r.err)
		}
		if r.fresh {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("completion count %d", n)
	}
	reopen()
	if err = db.FinishIDEDelegation(rec.Child, "FAILED", "later"); err == nil {
		t.Fatal("accepted conflicting delivery")
	}
	if rows, e := db.ListIDEDelegations(root, "parent"); e != nil || len(rows) != 1 || rows[0].State != "SUCCEEDED" {
		t.Fatal(rows, e)
	}
	if msgs, e := db.GetMessages("parent"); e != nil || len(msgs) != 1 || !strings.Contains(msgs[0].Content, "verified-fixture") || strings.Contains(msgs[0].Content, "internal-marker") {
		t.Fatal(msgs, e)
	}
	if _, fresh, e := claim("a"); e != nil || fresh {
		t.Fatal("replayed finished task", e)
	}
}
