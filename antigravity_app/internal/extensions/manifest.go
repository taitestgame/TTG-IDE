// ============================================================================
// TỆP: internal/extensions/manifest.go
// MỤC ĐÍCH: Định nghĩa Manifest, Package, MCPConfig, MCPServer và kiểm tra hợp lệ; đọc catalog từ tệp.
// LIÊN KẾT: Được install.go, manager.go và tool.go dùng; ReadCatalogFile nạp danh mục.
// ============================================================================

package extensions

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Manifest is one catalog entry. It mirrors the TTG IDE catalog shape but is
// stored as JSON so TTG needs no YAML dependency.
// [Manifest] Cấu trúc dữ liệu (struct) biểu diễn manifest (internal/extensions/manifest.go).
type Manifest struct {
	Name        string   `json:"name"`
	Title       string   `json:"title,omitempty"`
	Repo        string   `json:"repo"`
	SHA         string   `json:"sha"`
	Subdir      string   `json:"subdir,omitempty"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Maintainer  string   `json:"maintainer,omitempty"`
	Tier        string   `json:"tier,omitempty"`
	Category    string   `json:"category,omitempty"`
	DocsURL     string   `json:"docsUrl,omitempty"`
	RequiresEnv []string `json:"requiresEnv,omitempty"`
}

// Package is the on-disk Agent Plugins v1 bundle a manifest points at.
// [Package] Cấu trúc dữ liệu (struct) biểu diễn package (internal/extensions/manifest.go).
type Package struct {
	Manifest Manifest
	MCP      *MCPConfig // nil when the package ships no mcp.json
	Skills   []string   // absolute paths to skill directories
	Root     string     // absolute path of the checked-out subdir
}

// MCPConfig mirrors the Agent Plugins v1 mcp.json document.
// [MCPConfig] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP cấu hình hệ thống (internal/extensions/manifest.go).
type MCPConfig struct {
	Servers []MCPServer `json:"mcpServers"`
}

// MCPServer is one server declared by a package. Only the transports the
// existing MCP manager already supports are accepted.
// [MCPServer] Cấu trúc dữ liệu (struct) biểu diễn máy chủ giao thức MCP server (internal/extensions/manifest.go).
type MCPServer struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport,omitempty"`
	URL       string            `json:"url,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
}

var (
	fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
	pkgName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// Validate rejects entries that cannot be installed safely. A branch, tag or
// short SHA is refused because the pin is the trust model.
// [Manifest.Validate] Tác dụng: Xác thực dữ liệu validate | Gọi tới: pkgName.MatchString, fullSHA.MatchString, validateSubdir.
func (m Manifest) Validate() error {
	if !pkgName.MatchString(m.Name) {
		return fmt.Errorf("package name %q must be lowercase letters, digits, dot, dash or underscore", m.Name)
	}
	if !fullSHA.MatchString(strings.ToLower(m.SHA)) {
		return fmt.Errorf("package %q must pin a full 40-character commit SHA", m.Name)
	}
	repo := strings.TrimSpace(m.Repo)
	if !strings.HasPrefix(repo, "https://") && !strings.HasPrefix(repo, "ssh://") {
		return fmt.Errorf("package %q repo must be an https:// or ssh:// URL", m.Name)
	}
	if strings.ContainsAny(repo, " \t\n") {
		return fmt.Errorf("package %q repo URL contains whitespace", m.Name)
	}
	if err := validateSubdir(m.Subdir); err != nil {
		return fmt.Errorf("package %q: %w", m.Name, err)
	}
	return nil
}

// [validateSubdir] Tác dụng: Xác thực dữ liệu subdir | Gọi tới: filepath.Clean, filepath.FromSlash, filepath.IsAbs, filepath.VolumeName.
func validateSubdir(subdir string) error {
	if subdir == "" {
		return nil
	}
	// A POSIX-absolute subdir such as "/etc" is not IsAbs on Windows, so the
	// leading separator is checked directly on the slash form.
	if strings.HasPrefix(subdir, "/") || strings.HasPrefix(subdir, `\`) {
		return fmt.Errorf("subdir %q must stay inside the repository", subdir)
	}
	clean := filepath.Clean(filepath.FromSlash(subdir))
	if filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("subdir %q must stay inside the repository", subdir)
	}
	return nil
}

// ReadCatalogFile loads a JSON catalog of manifests.
// [ReadCatalogFile] Tác dụng: Đọc dữ liệu catalog tệp tin | Gọi tới: os.ReadFile, json.Unmarshal, filepath.Base, entry.Validate.
func ReadCatalogFile(path string) ([]Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Packages []Manifest `json:"packages"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, fmt.Errorf("parse catalog %s: %w", filepath.Base(path), err)
	}
	seen := make(map[string]bool, len(envelope.Packages))
	valid := envelope.Packages[:0]
	for _, entry := range envelope.Packages {
		if err := entry.Validate(); err != nil {
			continue
		}
		if seen[entry.Name] {
			continue
		}
		seen[entry.Name] = true
		valid = append(valid, entry)
	}
	return valid, nil
}
