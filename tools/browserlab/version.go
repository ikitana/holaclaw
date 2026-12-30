package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// codeVersion names the code the runs are made with: the commit, and when the
// tree has uncommitted changes to internal/, where the loop lives, a hash of
// them. The changes are kept as a patch, so a result can be traced back to
// the code even when it was never committed.
func codeVersion(ctx context.Context, s *store, label string) (string, error) {
	commit, err := git(ctx, "rev-parse", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("browserlab runs from the repository: %w", err)
	}
	v := strings.TrimSpace(string(commit))
	patch, err := git(ctx, "diff", "HEAD", "--", ":/internal")
	if err != nil {
		return "", err
	}
	root, err := git(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	top := strings.TrimSpace(string(root))
	// A new file is in no diff until it is added.
	added, err := git(ctx, "ls-files", "-z", "--others", "--exclude-standard", "--full-name", ":/internal")
	if err != nil {
		return "", err
	}
	for name := range strings.SplitSeq(string(added), "\x00") {
		if name == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(top, name))
		if err != nil {
			return "", err
		}
		patch = fmt.Appendf(patch, "\n=== new file: %s\n%s", name, b)
	}
	if len(patch) > 0 {
		sum := sha256.Sum256(patch)
		v += "+" + hex.EncodeToString(sum[:])[:6]
		if err := write(filepath.Join(s.dir, "versions", v+".patch"), patch); err != nil {
			return "", err
		}
	}
	if label != "" {
		v += " " + label
	}
	return v, nil
}

func git(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
