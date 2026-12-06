package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tapirtests/assistant/internal/generation"
)

// Diff renders the changes for both files, with /dev/null marking creation
// or deletion. Input bytes are copied into a private directory for diff.
func Diff(base, candidate generation.Pair) (string, error) {
	if Revision(base) == Revision(candidate) {
		return "", nil
	}
	dir, err := os.MkdirTemp("", "tapir-assistant-diff-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	var result strings.Builder
	for _, file := range []struct {
		name      string
		base      []byte
		candidate []byte
	}{
		{projectName, base.Project, candidate.Project},
		{rulesName, base.Rules, candidate.Rules},
	} {
		if sameFile(file.base, file.candidate) {
			continue
		}
		left, leftLabel, err := diffInput(dir, "base", "a/"+file.name, file.base)
		if err != nil {
			return "", err
		}
		right, rightLabel, err := diffInput(dir, "candidate", "b/"+file.name, file.candidate)
		if err != nil {
			return "", err
		}
		cmd := exec.Command("diff", "-u", "-L", leftLabel, "-L", rightLabel, left, right)
		cmd.Env = []string{"LC_ALL=C"}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		output, err := cmd.Output()
		var status *exec.ExitError
		if err != nil && (!errors.As(err, &status) || status.ExitCode() != 1) {
			return "", fmt.Errorf("diff %s: %w %s", file.name, err, strings.TrimSpace(stderr.String()))
		}
		if len(output) == 0 {
			// A transition between missing and empty files has no line hunk.
			fmt.Fprintf(&result, "diff --git a/%s b/%s\n", file.name, file.name)
			if file.base == nil {
				result.WriteString("new file mode 100644\n")
			} else {
				result.WriteString("deleted file mode 100644\n")
			}
			continue
		}
		result.Write(output)
	}
	return result.String(), nil
}

func diffInput(dir, name, label string, data []byte) (string, string, error) {
	if data == nil {
		return os.DevNull, "/dev/null", nil
	}
	path := filepath.Join(dir, name)
	return path, label, os.WriteFile(path, data, 0600)
}
