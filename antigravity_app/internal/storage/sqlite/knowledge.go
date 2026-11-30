// ============================================================================
// TỆP: internal/storage/sqlite/knowledge.go
// MỤC ĐÍCH: Lập chỉ mục, liệt kê, xóa và tra cứu nguồn tri thức (knowledge) theo scope trong SQLite.
// LIÊN KẾT: Phương thức của *DB: EnsureKnowledge, IndexKnowledge, ListKnowledge, DeleteKnowledge, RecallKnowledge; được app.go/agent gọi.
// ============================================================================

package sqlite

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	tfContext "ttgide/internal/context"
	"unicode"
)

// [KnowledgeSource] Cấu trúc dữ liệu (struct) biểu diễn kho tri thức RAG source (internal/storage/sqlite/knowledge.go).
type KnowledgeSource struct {
	Path    string `json:"path"`
	Hash    string `json:"hash"`
	Content string `json:"content"`
	Line    int    `json:"line"`
}

// [DB.EnsureKnowledge] Tác dụng: Đảm bảo khởi tạo sẵn sàng cho kho tri thức RAG | Gọi tới: Exec.
func (d *DB) EnsureKnowledge() error {
	_, err := d.conn.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS assistant_knowledge USING fts5(path UNINDEXED,scope UNINDEXED,hash UNINDEXED,line UNINDEXED,content,tokenize='unicode61 remove_diacritics 2')`)
	return err
}
// [knowledgeFile] Tác dụng: Xử lý nghiệp vụ kho tri thức RAG tệp tin | Gọi tới: filepath.Ext, filepath.Base, os.Open, f.Close, f.Stat, IsRegular, info.Size, f.ReadAt.
func knowledgeFile(path string) ([]byte, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if !strings.Contains(" .md .txt .go .py .js .jsx .ts .tsx .json .css .html .csv .log ", " "+ext+" ") || strings.HasPrefix(filepath.Base(path), ".") {
		return nil, fmt.Errorf("chỉ index tài liệu/mã nguồn văn bản, không index secret/binary")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 1024*1024 {
		return nil, fmt.Errorf("file phải là văn bản tối đa 1 MiB")
	}
	data := make([]byte, info.Size())
	n, err := f.ReadAt(data, 0)
	if err != nil && n != len(data) {
		return nil, err
	}
	if strings.IndexByte(string(data), 0) >= 0 {
		return nil, fmt.Errorf("không index binary")
	}
	return data, nil
}
// [DB.IndexKnowledge] Tác dụng: Đánh chỉ mục (Index) vào bộ nhớ kho tri thức RAG | Gọi tới: d.EnsureKnowledge, filepath.Abs, knowledgeFile, sha256.Sum256, tfContext.RedactRecallText, BeginTx, tx.Rollback, tx.ExecContext, tx.Commit.
func (d *DB) IndexKnowledge(ctx context.Context, scope, path string) (int, error) {
	if err := d.EnsureKnowledge(); err != nil {
		return 0, err
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return 0, err
	}
	data, err := knowledgeFile(path)
	if err != nil {
		return 0, err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	text := tfContext.RedactRecallText(string(data))
	runes := []rune(text)
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM assistant_knowledge WHERE scope=? AND path=?`, scope, path); err != nil {
		return 0, err
	}
	count := 0
	line := 1
	for start := 0; start < len(runes); start += 2400 {
		end := start + 3000
		if end > len(runes) {
			end = len(runes)
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO assistant_knowledge(path,scope,hash,line,content) VALUES(?,?,?,?,?)`, path, scope, hash, line, string(runes[start:end])); err != nil {
			return 0, err
		}
		next := start + 2400
		if next > len(runes) {
			next = len(runes)
		}
		line += strings.Count(string(runes[start:next]), "\n")
		count++
	}
	return count, tx.Commit()
}
// [DB.ListKnowledge] Tác dụng: Liệt kê danh sách kho tri thức RAG | Gọi tới: d.EnsureKnowledge, Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) ListKnowledge(scope string) ([]KnowledgeSource, error) {
	if err := d.EnsureKnowledge(); err != nil {
		return nil, err
	}
	rows, err := d.conn.Query(`SELECT path,hash,count(*) FROM assistant_knowledge WHERE scope=? GROUP BY path,hash ORDER BY path`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KnowledgeSource{}
	for rows.Next() {
		var v KnowledgeSource
		if err := rows.Scan(&v.Path, &v.Hash, &v.Line); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
// [DB.DeleteKnowledge] Tác dụng: Xóa dữ liệu kho tri thức RAG | Gọi tới: d.EnsureKnowledge, Exec.
func (d *DB) DeleteKnowledge(scope, path string) error {
	if err := d.EnsureKnowledge(); err != nil {
		return err
	}
	_, err := d.conn.Exec(`DELETE FROM assistant_knowledge WHERE scope=? AND path=?`, scope, path)
	return err
}
// [DB.RecallKnowledge] Tác dụng: Xử lý nghiệp vụ recall kho tri thức RAG | Gọi tới: d.EnsureKnowledge, unicode.IsLetter, unicode.IsNumber, QueryContext, rows.Next, rows.Scan, rows.Close, rows.Err, knowledgeFile.
func (d *DB) RecallKnowledge(ctx context.Context, scope, query string) ([]KnowledgeSource, error) {
	if err := d.EnsureKnowledge(); err != nil {
		return nil, err
	}
	terms := []string{}
	seen := map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if len([]rune(word)) < 2 || seen[word] {
			continue
		}
		seen[word] = true
		terms = append(terms, `"`+word+`"`)
		if len(terms) == 12 {
			break
		}
	}
	if len(terms) == 0 {
		return nil, nil
	}
	rows, err := d.conn.QueryContext(ctx, `SELECT path,hash,line,snippet(assistant_knowledge,4,'','',' … ',70) FROM assistant_knowledge WHERE assistant_knowledge MATCH ? AND scope=? ORDER BY rank LIMIT 8`, "content : ("+strings.Join(terms, " OR ")+")", scope)
	if err != nil {
		return nil, err
	}
	candidates := []KnowledgeSource{}
	for rows.Next() {
		var v KnowledgeSource
		if err := rows.Scan(&v.Path, &v.Hash, &v.Line, &v.Content); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := []KnowledgeSource{}
	seen = map[string]bool{}
	for _, v := range candidates {
		if seen[v.Path] {
			continue
		}
		data, err := knowledgeFile(v.Path)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != v.Hash {
			continue
		}
		seen[v.Path] = true
		r := []rune(v.Content)
		if len(r) > 1200 {
			v.Content = string(r[:1200])
		}
		out = append(out, v)
		if len(out) == 4 {
			break
		}
	}
	return out, nil
}
