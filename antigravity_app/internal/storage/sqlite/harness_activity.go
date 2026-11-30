// ============================================================================
// TỆP: internal/storage/sqlite/harness_activity.go
// MỤC ĐÍCH: Ghi và đọc nhật ký hoạt động harness (chỉ metadata, không lưu prompt hay thông tin nhạy cảm).
// LIÊN KẾT: Phương thức của *DB (RecordHarnessActivity, GetHarnessActivity) dùng bảng harness_activity trong schema.go.
// ============================================================================

package sqlite

import (
	"context"
	"time"
)

// [HarnessActivity] Cấu trúc dữ liệu (struct) biểu diễn harness activity (internal/storage/sqlite/harness_activity.go).
type HarnessActivity struct {
	ID         int64  `json:"id"`
	SessionID  string `json:"sessionId"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Success    bool   `json:"success"`
	DurationMs int64  `json:"durationMs"`
	Count      int64  `json:"count"`
	CreatedAt  string `json:"createdAt"`
}

// Store metadata only: no prompts, arguments, results, credentials or reasoning.
// [DB.RecordHarnessActivity] Tác dụng: Ghi nhận lịch sử / số liệu harness activity | Gọi tới: context.WithTimeout, context.Background, cancel, BeginTx, tx.Rollback, tx.ExecContext, tx.Commit.
func (d *DB) RecordHarnessActivity(entry HarnessActivity) error {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO harness_activity(session_id,kind,name,success,duration_ms,item_count,created_at) VALUES(?,?,?,?,?,?,?)`, entry.SessionID, entry.Kind, entry.Name, entry.Success, entry.DurationMs, entry.Count, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM harness_activity WHERE id <= (SELECT MAX(id)-2000 FROM harness_activity)`); err != nil {
		return err
	}
	return tx.Commit()
}

// [DB.GetHarnessActivity] Tác dụng: Lấy thông tin / trạng thái của harness activity | Gọi tới: Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) GetHarnessActivity(limit int) ([]HarnessActivity, error) {
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	rows, err := d.conn.Query(`SELECT id,session_id,kind,name,success,duration_ms,item_count,created_at FROM harness_activity ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []HarnessActivity{}
	for rows.Next() {
		var entry HarnessActivity
		if err := rows.Scan(&entry.ID, &entry.SessionID, &entry.Kind, &entry.Name, &entry.Success, &entry.DurationMs, &entry.Count, &entry.CreatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
