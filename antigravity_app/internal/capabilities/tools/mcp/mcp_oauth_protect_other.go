//go:build !windows
// TỆP: internal/capabilities/tools/mcp/mcp_oauth_protect_other.go
// MỤC ĐÍCH: Stub bảo vệ quyền tệp OAuth MCP trên các hệ điều hành không phải Windows.

package mcp

// [protectOAuthRecord] Tác dụng: Xử lý nghiệp vụ protect oauth record | Tệp: internal/capabilities/tools/mcp/mcp_oauth_protect_other.go.
func protectOAuthRecord(data []byte) ([]byte, error)   { return data, nil }
// [unprotectOAuthRecord] Tác dụng: Xử lý nghiệp vụ unprotect oauth record | Tệp: internal/capabilities/tools/mcp/mcp_oauth_protect_other.go.
func unprotectOAuthRecord(data []byte) ([]byte, error) { return data, nil }
