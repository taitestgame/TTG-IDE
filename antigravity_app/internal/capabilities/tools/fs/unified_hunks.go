package fs

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var unifiedHunkHeader = regexp.MustCompile("^@@ -([0-9]+)(?:,([0-9]+))? \\+([0-9]+)(?:,([0-9]+))? @@(?: .*)?$")

// The caller owns path validation, authorization, and the checked atomic write.
func applyUnifiedHunks(content, patch string) (string, error) {
	if len(patch) > 1<<20 || !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return "", fmt.Errorf("unified diff requires a text file and a patch of at most 1 MiB")
	}
	lines := strings.SplitAfter(content, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	hunks := strings.Split(strings.TrimSuffix(strings.ReplaceAll(patch, "\r\n", "\n"), "\n"), "\n")
	var output strings.Builder
	oldPos, newPos := 0, 0
	for i := 0; i < len(hunks); {
		header := unifiedHunkHeader.FindStringSubmatch(hunks[i])
		if header == nil {
			return "", fmt.Errorf("expected a unified hunk header on patch line %d", i+1)
		}
		oldStart, oldCount, err := unifiedHunkRange(header[1], header[2])
		if err != nil {
			return "", err
		}
		newStart, newCount, err := unifiedHunkRange(header[3], header[4])
		if err != nil {
			return "", err
		}
		if oldStart < oldPos || oldStart > len(lines) || newStart-newPos != oldStart-oldPos {
			return "", fmt.Errorf("unified diff hunk has an invalid or overlapping position")
		}
		if oldCount == 0 && newCount != 0 && oldStart == len(lines) && oldStart > 0 &&
			!strings.HasSuffix(lines[oldStart-1], "\n") && oldPos < oldStart {
			return "", fmt.Errorf("unified diff must include the existing last line to add its newline")
		}
		for _, line := range lines[oldPos:oldStart] {
			output.WriteString(line)
		}
		oldPos, newPos = oldStart, newStart
		i++
		for i < len(hunks) && !strings.HasPrefix(hunks[i], "@@") {
			line := hunks[i]
			i++
			if line == "" || !strings.ContainsRune(" +-", rune(line[0])) {
				return "", fmt.Errorf("invalid unified diff line %d", i)
			}
			value := line[1:] + "\n"
			if i < len(hunks) && hunks[i] == "\\ No newline at end of file" {
				value = line[1:]
				i++
			}
			if line[0] != '+' {
				if oldCount == 0 || oldPos == len(lines) || lines[oldPos] != value {
					return "", fmt.Errorf("unified diff does not match the current file at line %d", oldPos+1)
				}
				oldPos++
				oldCount--
			}
			if line[0] != '-' {
				if newCount == 0 {
					return "", fmt.Errorf("unified diff has more output lines than declared")
				}
				output.WriteString(value)
				newPos++
				newCount--
				if !strings.HasSuffix(value, "\n") && (newCount != 0 || oldCount != len(lines)-oldPos || i != len(hunks)) {
					return "", fmt.Errorf("missing newline marker must occur at the end of the patched file")
				}
			}
		}
		if oldCount != 0 || newCount != 0 {
			return "", fmt.Errorf("unified diff hunk line counts do not match its header")
		}
	}
	for _, line := range lines[oldPos:] {
		output.WriteString(line)
	}
	return output.String(), nil
}

func unifiedHunkRange(startText, countText string) (int, int, error) {
	start, err := strconv.Atoi(startText)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid unified diff position")
	}
	count := 1
	if countText != "" {
		count, err = strconv.Atoi(countText)
	}
	if err != nil || (start == 0 && count != 0) {
		return 0, 0, fmt.Errorf("invalid unified diff range")
	}
	if count > 0 {
		start--
	}
	return start, count, nil
}
