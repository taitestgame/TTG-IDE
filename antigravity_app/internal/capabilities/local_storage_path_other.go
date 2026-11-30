//go:build !windows

package capabilities

func storageReparsePoint(path string) (bool, error) { return false, nil }
