// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eshu-hq/eshu-sdk/collector/seed"
)

func TestRunDispatchesSeedSubcommand(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"seed", "--bad-flag"},
		strings.NewReader(""), &stdout, &stderr, func(string) string { return "" })
	if err == nil {
		t.Error("run(seed --bad-flag) = nil, want the seed flag failure through the dispatch")
	}
}

func TestRunClaimRejectsUnknownFlag(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"--no-such-flag"},
		strings.NewReader(""), &stdout, &stderr, func(string) string { return "" })
	if err == nil {
		t.Error("run(--no-such-flag) = nil, want the claim flag parse failure")
	}
}

func TestRunSeedFailsWhenDestIsAFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	writeFile(t, blocker, "x", 0o600)
	var stdout bytes.Buffer
	if err := runSeed([]string{"--dest", blocker}, &stdout, func(string) string { return "" }); err == nil {
		t.Error("runSeed(dest is a file) = nil, want the seed failure")
	}
}

func TestSelectImageRefMatrix(t *testing.T) {
	t.Parallel()

	if got := seed.SelectImageRef("", ""); got != "" {
		t.Errorf("SelectImageRef(unset) = %q, want empty", got)
	}
	if got := seed.SelectImageRef("flag-ref\n", "env-ref"); got != "flag-ref" {
		t.Errorf("SelectImageRef() = %q, want the flag value with one newline trimmed", got)
	}
	if got := seed.SelectImageRef("", "env-ref\n"); got != "env-ref" {
		t.Errorf("SelectImageRef() = %q, want the environment value with one newline trimmed", got)
	}
}
