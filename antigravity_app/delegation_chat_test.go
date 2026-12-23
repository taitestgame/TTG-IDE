package main

import (
	"path/filepath"
	"strings"
	"testing"
	"ttgide/internal/storage/sqlite"
	"unicode/utf8"
)

func TestDelegationChatReport(t *testing.T) {
	root := t.TempDir()
	db, err := sqlite.Open(filepath.Join(root, "check.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	full := strings.Repeat("Đã chạy kiểm thử. ", 135) + "\nHTTP 200"
	if delegationChatAnswer(full) != full || !utf8.ValidString(delegationChatAnswer(strings.Repeat("Đ", 20000)+"x")) {
		t.Fatal("truncated or broken UTF-8")
	}
	if err = db.SaveSession("child", "test", root); err != nil {
		t.Fatal(err)
	}
	if err = db.SaveMessage("a", "child", "assistant", full, "{}"); err != nil {
		t.Fatal(err)
	}
	m := []sqlite.MessageRecord{{ID: "delegation_result_child", Sender: "assistant", SessionID: "parent", Content: "report\n\n" + truncateUTF8BytesSupervision(full, 1000)}}
	rows := []sqlite.IDEDelegation{{Child: "child", Parent: "other", State: "SUCCEEDED"}}
	restoreDelegationAnswers(db, "parent", rows, m)
	if strings.Contains(m[0].Content, "HTTP") {
		t.Fatal("wrong parent")
	}
	rows[0].Parent = "parent"
	restoreDelegationAnswers(db, "parent", rows, m)
	if m[0].Content != "report\n\n"+full {
		t.Fatal("legacy report still truncated")
	}
}
