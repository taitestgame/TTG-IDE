// ============================================================================
// TỆP: internal/storage/sqlite/notch_history.go
// MỤC ĐÍCH: Lấy lịch sử tin nhắn rút gọn (văn bản, đường dẫn đính kèm) cho giao diện notch nổi.
// LIÊN KẾT: *DB.NotchMessages trả về MessageRecord (operations.go); app.go gọi để hiển thị.
// ============================================================================

package sqlite

import "fmt"

// The floating view reads bounded text and attachment paths, never embedded image blobs or tool traces.
// [DB.NotchMessages] Tác dụng: Xử lý nghiệp vụ thanh trợ lý nổi (Notch) danh sách tin nhắn | Gọi tới: Scan, QueryRow, Query, rows.Close, rows.Next, rows.Scan, rows.Err.
func (d *DB) NotchMessages(workspace, session string) ([]MessageRecord, error) {
	var exists int
	if err := d.conn.QueryRow(`SELECT count(*) FROM sessions WHERE id=? AND workspace_path=?`, session, workspace).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, fmt.Errorf("phiên không thuộc dự án này")
	}
	rows, err := d.conn.Query(`SELECT id,session_id,sender,
 CASE WHEN instr(content,'[IMAGE_BASE64:')>0 THEN substr(content,1,min(8000,instr(content,'[IMAGE_BASE64:')-1)) ELSE substr(content,1,8000) END,
 CASE WHEN json_valid(tool_calls_json) THEN json_object('files',coalesce(json_extract(tool_calls_json,'$.files'),json_extract(tool_calls_json,'$.artifacts'),json_extract(tool_calls_json,'$.plan.artifacts'))) ELSE '{}' END,timestamp
 FROM messages WHERE session_id=? AND sender IN ('user','assistant','agent','error') ORDER BY rowid DESC LIMIT 25`, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MessageRecord{}
	for rows.Next() {
		var m MessageRecord
		if err := rows.Scan(&m.ID, &m.SessionID, &m.Sender, &m.Content, &m.ToolCallsJSON, &m.Timestamp); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}
