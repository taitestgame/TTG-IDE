// ============================================================================
// TỆP: internal/skills/bundle.go
// MỤC ĐÍCH: Nạp các bundle kỹ năng (JSON) có cache theo digest và mở rộng danh sách skill/bundle được yêu cầu.
// LIÊN KẾT: Gọi LoadBundles, BundleNames, ExpandRequestedSkills; được tầng tool skills và context engine sử dụng.
// ============================================================================

package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Bundle is a named group of skills loaded together under one command. It
// mirrors the TTG IDE `skill-bundles/` concept, stored as JSON so TTG keeps its
// no-YAML dependency rule.
// [Bundle] Cấu trúc dữ liệu (struct) biểu diễn bundle (internal/skills/bundle.go).
type Bundle struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Skills      []string `json:"skills"`
	Instruction string   `json:"instruction,omitempty"`
}

// [bundleCacheEntry] Cấu trúc dữ liệu (struct) biểu diễn bundle cache entry (internal/skills/bundle.go).
type bundleCacheEntry struct {
	modTime time.Time
	size    int64
	digest  string
	bundle  Bundle
	valid   bool
	warning string
}

var (
	bundleCacheMu sync.RWMutex
	bundleCache   = make(map[string]bundleCacheEntry)
)

// LoadBundles reads `<root>/*.json` from a bundles directory with content-digest
// caching. A missing directory is an empty set. A malformed file is skipped with
// its reason so one broken bundle cannot hide the rest.
// [LoadBundles] Tác dụng: Nạp dữ liệu bundles | Gọi tới: os.ReadDir, entry.IsDir, entry.Type, filepath.Ext, entry.Name, os.Lstat, IsRegular, info.Size, Equal, os.ReadFile, err.Error, info.ModTime, sha256.Sum256, hex.EncodeToString, json.Unmarshal.
func LoadBundles(dir string) (map[string]Bundle, []string) {
	bundles := make(map[string]Bundle)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return bundles, nil
	}
	var warnings []string
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 64*1024 {
			warnings = append(warnings, entry.Name()+": not a readable regular file")
			continue
		}

		bundleCacheMu.RLock()
		cached, ok := bundleCache[path]
		bundleCacheMu.RUnlock()

		if ok && cached.modTime.Equal(info.ModTime()) && cached.size == info.Size() {
			if cached.valid {
				bundles[strings.ToLower(cached.bundle.Name)] = cached.bundle
			} else if cached.warning != "" {
				warnings = append(warnings, cached.warning)
			}
			continue
		}

		data, err := os.ReadFile(path)
		if err != nil {
			msg := entry.Name() + ": " + err.Error()
			warnings = append(warnings, msg)
			bundleCacheMu.Lock()
			bundleCache[path] = bundleCacheEntry{modTime: info.ModTime(), size: info.Size(), valid: false, warning: msg}
			bundleCacheMu.Unlock()
			continue
		}

		digestBytes := sha256.Sum256(data)
		digest := hex.EncodeToString(digestBytes[:])

		bundleCacheMu.RLock()
		if ok && cached.digest == digest && cached.size == info.Size() {
			bundleCacheMu.RUnlock()
			if cached.valid {
				bundles[strings.ToLower(cached.bundle.Name)] = cached.bundle
			} else if cached.warning != "" {
				warnings = append(warnings, cached.warning)
			}
			continue
		}
		bundleCacheMu.RUnlock()

		var bundle Bundle
		if err := json.Unmarshal(data, &bundle); err != nil {
			msg := entry.Name() + ": invalid JSON"
			warnings = append(warnings, msg)
			bundleCacheMu.Lock()
			bundleCache[path] = bundleCacheEntry{modTime: info.ModTime(), size: info.Size(), digest: digest, valid: false, warning: msg}
			bundleCacheMu.Unlock()
			continue
		}
		if bundle.Name == "" {
			bundle.Name = strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		}
		members := bundle.Skills[:0]
		for _, member := range bundle.Skills {
			if member = strings.TrimSpace(member); member != "" {
				members = append(members, member)
			}
		}
		if len(members) == 0 {
			msg := entry.Name() + ": bundle declares no skills"
			warnings = append(warnings, msg)
			bundleCacheMu.Lock()
			bundleCache[path] = bundleCacheEntry{modTime: info.ModTime(), size: info.Size(), digest: digest, valid: false, warning: msg}
			bundleCacheMu.Unlock()
			continue
		}
		bundle.Skills = members
		bundleCacheMu.Lock()
		bundleCache[path] = bundleCacheEntry{modTime: info.ModTime(), size: info.Size(), digest: digest, bundle: bundle, valid: true}
		bundleCacheMu.Unlock()

		bundles[strings.ToLower(bundle.Name)] = bundle
	}
	return bundles, warnings
}

// BundleNames lists loaded bundles sorted by name.
// [BundleNames] Tác dụng: Xử lý nghiệp vụ bundle names | Tệp: internal/skills/bundle.go.
func BundleNames(bundles map[string]Bundle) []string {
	names := make([]string, 0, len(bundles))
	for _, bundle := range bundles {
		names = append(names, bundle.Name)
	}
	sort.Strings(names)
	return names
}

// ExpandRequestedSkills resolves a mixed list of skill names and bundle names
// into the ordered skill names that should be loaded. A bundle expands to its
// members in declaration order and is documented in the returned notes; the
// first occurrence of a name wins so a bundle member listed twice loads once.
// [ExpandRequestedSkills] Tác dụng: Xử lý nghiệp vụ expand requested bộ kỹ năng (Skills) | Gọi tới: add.
func ExpandRequestedSkills(requested []string, bundles map[string]Bundle) (names []string, notes []string) {
	seen := make(map[string]bool, len(requested))
	add := func(name string) {
		key := strings.ToLower(name)
		if seen[key] {
			return
		}
		seen[key] = true
		names = append(names, name)
	}
	for _, entry := range requested {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		bundle, ok := bundles[strings.ToLower(strings.TrimPrefix(entry, "/"))]
		if !ok {
			add(entry)
			continue
		}
		if bundle.Description != "" {
			notes = append(notes, fmt.Sprintf("bundle %q: %s", bundle.Name, bundle.Description))
		} else {
			notes = append(notes, fmt.Sprintf("bundle %q", bundle.Name))
		}
		if bundle.Instruction != "" {
			notes = append(notes, "bundle instruction: "+bundle.Instruction)
		}
		for _, member := range bundle.Skills {
			add(member)
		}
	}
	return names, notes
}
