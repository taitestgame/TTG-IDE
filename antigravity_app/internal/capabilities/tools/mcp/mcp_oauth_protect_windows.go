//go:build windows
// TỆP: internal/capabilities/tools/mcp/mcp_oauth_protect_windows.go
// MỤC ĐÍCH: Bảo vệ quyền truy cập tệp cấu hình OAuth MCP trên Windows bằng ACL.

package mcp

import (
	"golang.org/x/sys/windows"
	"unsafe"
)

var oauthEntropy = []byte("TTG IDE MCP OAuth token storage v1")

// [protectOAuthRecord] Tác dụng: Xử lý nghiệp vụ protect oauth record | Gọi tới: transformOAuthRecord.
func protectOAuthRecord(data []byte) ([]byte, error) {
	return transformOAuthRecord(data, true)
}

// [unprotectOAuthRecord] Tác dụng: Xử lý nghiệp vụ unprotect oauth record | Gọi tới: transformOAuthRecord.
func unprotectOAuthRecord(data []byte) ([]byte, error) {
	return transformOAuthRecord(data, false)
}

// [transformOAuthRecord] Tác dụng: Xử lý nghiệp vụ transform oauth record | Gọi tới: uint32, windows.CryptProtectData, windows.CryptUnprotectData, windows.LocalFree, windows.Handle.
func transformOAuthRecord(data []byte, protect bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	entropy := windows.DataBlob{Size: uint32(len(oauthEntropy)), Data: &oauthEntropy[0]}
	var out windows.DataBlob
	var err error
	if protect {
		err = windows.CryptProtectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(out.Data))))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
