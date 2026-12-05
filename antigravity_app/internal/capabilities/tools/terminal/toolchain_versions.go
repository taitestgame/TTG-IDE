package terminal

import "strings"

// Only accept direct version queries. Every accepted token is translated to
// fixed argv. The original shell text never reaches the sandboxed process.
func parseToolchainVersionCommands(command string) []string {
	parts := strings.Split(command, ";")
	if len(parts) > 8 || strings.ContainsAny(command, "\r\n") {
		return nil
	}
	probes := make([]string, 0, len(parts))
	for _, part := range parts {
		argv := strings.Fields(part)
		if len(argv) != 2 {
			return nil
		}
		name := strings.ToLower(argv[0])
		switch name {
		case "node", "node.exe":
			name = "node"
		case "python", "python.exe":
			name = "python"
		case "npm", "npm.cmd", "npm.ps1":
			name = "npm"
		default:
			return nil
		}
		if argv[1] != "--version" && !(argv[1] == "-v" && name != "python") && !(argv[1] == "-V" && name == "python") {
			return nil
		}
		probes = append(probes, name)
	}
	return probes
}
