//go:build !windows

package desktop

func findInstalledDesktopExecutable(_ string, _ []string) (string, error) { return "", nil }
