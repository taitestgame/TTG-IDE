package terminal

import (
	"context"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
	"ttgide/internal/capabilities"
)

func TestToolchainVersionCommandsAreDirectOnly(t *testing.T) {
	if got := parseToolchainVersionCommands("node --version; python --version; npm --version"); !reflect.DeepEqual(got, []string{"node", "python", "npm"}) {
		t.Fatalf("version probes = %v", got)
	}
	for _, command := range []string{"node --version; unknown --version", "node --version | echo", "node --version > version.txt", ".\\node.exe --version", "python -v", "node --version\nnpm --version", "npm --version; echo x"} {
		if probes := parseToolchainVersionCommands(command); probes != nil {
			t.Errorf("accepted %q as %v", command, probes)
		}
	}
}

func TestToolchainVersionsUseVerifiedAppContainer(t *testing.T) {
	for _, program := range []string{"node.exe", "python.exe", "npm.cmd"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("installed %s is required for this sandbox integration test", program)
		}
	}
	const command = "node --version; python --version; npm --version"
	ctx, sink := capabilities.WithToolEvidenceSink(context.Background())
	started := 0
	output, err := runToolchainVersions(ctx, t.TempDir(), command, parseToolchainVersionCommands(command), 30*time.Second, func() { started++ })
	if err != nil || started != 3 || len(strings.Fields(output)) != 4 || !strings.Contains(output, "Python ") {
		t.Fatalf("expected three version outputs, started=%d, err=%v, output=%q", started, err, output)
	}
	evidence := sink.Snapshot()
	if b := evidence.Boundary; b == nil || b.Kind != capabilities.ToolchainVersionBoundary || !b.ExternalEffectsBlocked || !b.JobObjectIsolated || !b.SanitizedEnv {
		t.Fatalf("unverified sandbox: %+v", b)
	}
	if p := evidence.Process; p == nil || !p.Done || p.ExitCode == nil || *p.ExitCode != 0 || p.Canceled {
		t.Fatalf("unverified process exit: %+v", p)
	}
}
