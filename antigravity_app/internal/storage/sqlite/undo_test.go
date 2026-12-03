package sqlite

import (
	"path/filepath"
	"testing"
)

func TestUndoInvalidatesOnlyTheAffectedCompletedSession(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range []string{"first", "second"} {
		if err := db.SaveSession(id, id, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		for _, m := range []string{"keep", "undo"} {
			if err := db.SaveMessage(id+m, id, "user", m, ""); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.conn.Exec("INSERT INTO next_harness_events VALUES (?,1,'user','{}')", id); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.DeleteMessagesFromId("first", "firstundo"); err == nil {
		t.Fatal("undid an active turn")
	}
	if err := db.DeleteMessagesFromId("second", "absent"); err != nil {
		t.Fatal(err)
	}
	before, err := db.GetMessages("first")
	if err != nil || len(before) != 2 {
		t.Fatalf("active transcript changed: %d, %v", len(before), err)
	}
	if _, err := db.conn.Exec("INSERT INTO next_harness_events VALUES ('first',2,'final','{}')"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteMessagesFromId("first", "firstundo"); err != nil {
		t.Fatal(err)
	}
	after, err := db.GetMessages("first")
	if err != nil || len(after) != 1 || after[0].Content != "keep" {
		t.Fatalf("retained transcript: %v, %v", after, err)
	}
	for id, want := range map[string]int{"first": 0, "second": 1} {
		var count int
		if err := db.conn.QueryRow("SELECT COUNT(*) FROM next_harness_events WHERE session=?", id).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: events=%d, %v", id, count, err)
		}
	}
}
