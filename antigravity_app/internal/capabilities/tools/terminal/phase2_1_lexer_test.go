package terminal

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"ttgide/internal/capabilities"
	fsTools "ttgide/internal/capabilities/tools/fs"
)

func TestPhase2_1_Task4_TerminalParserBoundaries(t *testing.T) {
	t.Run("01_BlockCommentsContainingAmpersandsIgnored", func(t *testing.T) {
		cmd := "Write-Output 'a' <# comment && ignored || also_ignored #>"
		segs, ops, hasChain, err := lexTopLevelConditionalChain(cmd)
		if err != nil {
			t.Fatalf("unexpected lexer error on valid block comment: %v", err)
		}
		if hasChain || len(segs) != 0 || len(ops) != 0 {
			t.Errorf("[REPRODUCED T4-1] lexTopLevelConditionalChain falsely split inside <# ... #> block comment: segs=%q ops=%q", segs, ops)
		}
	})

	t.Run("02_HereStringsSingleAndDoublePreserved", func(t *testing.T) {
		singleHere := "$s = @'\nline1 && line2 || line3\nit's && literal \"quoted && too\"\n<# not a comment #>\n'@\nWrite-Output $s"
		_, _, hasChainS, errS := lexTopLevelConditionalChain(singleHere)
		if errS != nil || hasChainS {
			t.Errorf("[REPRODUCED T4-2a] single here-string split on &&: err=%v hasChain=%v", errS, hasChainS)
		}

		doubleHere := "$d = @\"\nhello && world \"unescaped inner && quote\" `\"escaped`\"\n\"@\nWrite-Output $d"
		_, _, hasChainD, errD := lexTopLevelConditionalChain(doubleHere)
		if errD != nil || hasChainD {
			t.Errorf("[REPRODUCED T4-2b] double here-string split on &&: err=%v hasChain=%v", errD, hasChainD)
		}
	})

	t.Run("03_BacktickEscapesAndQuotedSubexpressions", func(t *testing.T) {
		subExprQuoted := `Write-Output "outer $(Write-Output "x && y")"`
		_, _, hasChainSub, errSub := lexTopLevelConditionalChain(subExprQuoted)
		if errSub != nil || hasChainSub {
			t.Errorf("[REPRODUCED T4-3a] nested quotes inside $() subexpression split on &&: err=%v hasChain=%v", errSub, hasChainSub)
		}

		backtickEsc := "Write-Output `\"a && b`\""
		_ = backtickEsc
		escapedAmp := "Write-Output a `&`& b"
		_, _, hasChainEsc, errEsc := lexTopLevelConditionalChain(escapedAmp)
		if errEsc != nil || hasChainEsc {
			t.Errorf("[REPRODUCED T4-3b] backtick-escaped `&`& treated as conditional chain: err=%v hasChain=%v", errEsc, hasChainEsc)
		}
	})

	t.Run("04_NestedUnquotedConditionalChainRejectedSafelyOnPS5", func(t *testing.T) {
		nested := `(cmd /c "exit /b 1" && Write-Output SHOULD_NOT_TRANSFORM)`
		_, _, _, err := lexTopLevelConditionalChain(nested)
		if err == nil {
			t.Errorf("[REPRODUCED T4-4] nested unquoted && inside (...) was not safely rejected by PowerShell 5 lexer")
		}
	})

	t.Run("05_RealWindowsPowerShell5Execution", func(t *testing.T) {
		if runtime.GOOS != "windows" {
			t.Skip("Windows PowerShell 5.1 execution test runs on Windows host")
		}
		ws := t.TempDir()
		cm := capabilities.NewManager()
		fsTools.RegisterFSTools(cm, ws)
		RegisterTerminalTools(cm, ws)

		// Architect exact reproducer: block comment with &&
		out1, err1 := cm.Execute(context.Background(), "run_command", map[string]any{
			"command": "Write-Output 'a' <# comment && ignored #>",
			"cwd":     ws,
		})
		if err1 != nil || strings.TrimSpace(out1) != "a" {
			t.Errorf("[REPRODUCED T4-5a] real PowerShell failed on block comment with &&: err=%v out=%q", err1, out1)
		}

		// Block comment + valid top-level && chain
		out2, err2 := cm.Execute(context.Background(), "run_command", map[string]any{
			"command": "Write-Output 'first' <# a && b #> && Write-Output 'second'",
			"cwd":     ws,
		})
		if err2 != nil || !strings.Contains(out2, "first") || !strings.Contains(out2, "second") {
			t.Errorf("valid chain with block comment failed: err=%v out=%q", err2, out2)
		}

		// Here-string containing && + valid && chain
		hereCmd := "$txt = @'\nalpha && beta\n'@\nWrite-Output $txt && Write-Output 'DONE_HERE'"
		out3, err3 := cm.Execute(context.Background(), "run_command", map[string]any{
			"command": hereCmd,
			"cwd":     ws,
		})
		if err3 != nil || !strings.Contains(out3, "alpha && beta") || !strings.Contains(out3, "DONE_HERE") {
			t.Errorf("here-string + && chain failed: err=%v out=%q", err3, out3)
		}

		// Subexpression with inner double quotes containing &&
		out4, err4 := cm.Execute(context.Background(), "run_command", map[string]any{
			"command": `Write-Output "res=$(Write-Output "inner && literal")"`,
			"cwd":     ws,
		})
		if err4 != nil || strings.TrimSpace(out4) != "res=inner && literal" {
			t.Errorf("subexpression with inner quotes && failed: err=%v out=%q", err4, out4)
		}

		// Nested unquoted && inside (...) must fail safely and NEVER execute second step!
		marker := filepath.Join(ws, "nested_ran.txt")
		_, err5 := cm.Execute(context.Background(), "run_command", map[string]any{
			"command": `(cmd /c "exit /b 1" && Set-Content -Path "nested_ran.txt" -Value "bad")`,
			"cwd":     ws,
		})
		if err5 == nil {
			t.Errorf("expected nested unquoted && inside (...) to fail safely on PowerShell 5.1")
		}
		if _, sErr := os.Stat(marker); sErr == nil {
			t.Errorf("nested command executed second branch despite failure!")
		}
	})
}
