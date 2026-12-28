package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// DiffProto sends only validated local inputs to buf. Its diagnostics are JSON lines.
func DiffProto(oldPath, newPath, root string) ([]DeltaFinding, error) {
	bin, err := exec.LookPath("buf")
	if err != nil {
		return nil, err
	}
	valid := regexp.MustCompile(`^[a-zA-Z0-9_./][a-zA-Z0-9_./-]*$`)
	for _, path := range []*string{&oldPath, &newPath} {
		if !valid.MatchString(*path) || !filepath.IsLocal(strings.TrimPrefix(*path, "/")) {
			return nil, fmt.Errorf("invalid buf input %q", *path)
		}
		dir, rel, err := ResolveConfined(root, *path)
		if err != nil {
			return nil, err
		}
		base, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer base.Close()
		fi, err := base.Lstat(rel)
		if err != nil || !(fi.IsDir() || fi.Mode().IsRegular() && filepath.Ext(rel) == ".proto") {
			return nil, fmt.Errorf("expected local proto file or directory: %s", rel)
		}
		*path = filepath.Join(dir, rel)
	}
	ctx, cancel := context.WithTimeout(context.Background(), Deadline)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "breaking", "--against", oldPath, "--error-format", "json", "--", newPath)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	findings := []DeltaFinding{}
	raw := stdout.Bytes()
	if len(raw) == 0 {
		raw = stderr.Bytes()
	}
	if err == nil || len(raw) == 0 {
		return findings, err
	}
	for line := range bytes.Lines(raw) {
		var issue struct{ Path, Type, Message string }
		if json.Unmarshal(line, &issue) != nil || issue.Type == "" {
			return nil, fmt.Errorf("buf breaking: %w: %.512s", err, append(stdout.Bytes(), stderr.Bytes()...))
		}
		findings = append(findings, DeltaFinding{"proto_" + strings.ToLower(issue.Type), "PROTO", issue.Path, issue.Message})
	}
	return findings, nil
}
