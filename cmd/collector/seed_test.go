// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	collector "github.com/eshu-hq/eshu-collector-cicd-run"
	"github.com/eshu-hq/eshu-sdk/collector/seed"
)

const goodImage = "ghcr.io/eshu-hq/eshu-collector-cicd-run@sha256:" +
	"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func writeFile(t *testing.T, path string, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedManifestMatchesTheRepositoryManifest(t *testing.T) {
	t.Parallel()

	onDisk, err := os.ReadFile(filepath.Join("..", "..", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(onDisk, collector.ManifestYAML) {
		t.Fatal("embedded manifest differs from manifest.yaml")
	}
}

// TestSeedFromTheBuiltBinary builds the real static binary and runs its seed
// subcommand, proving the init-container contract end to end: the seeded
// collector is byte-identical to the running binary and the manifest is the
// embedded one, with no shell involved.
func TestSeedFromTheBuiltBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the collector binary")
	}
	t.Parallel()

	dir := t.TempDir()
	binary := filepath.Join(dir, "collector-built")
	build := exec.CommandContext(context.Background(), "go", "build", "-trimpath", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build error = %v\n%s", err, output)
	}
	dest := filepath.Join(dir, "home", "component")
	seedCmd := exec.CommandContext(context.Background(), binary, "seed", "--dest", dest, "--image-ref", goodImage)
	if output, err := seedCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed error = %v\n%s", err, output)
	}
	built, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	seeded, err := os.ReadFile(filepath.Join(dest, "collector"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(built, seeded) {
		t.Fatal("seeded collector differs from the running binary")
	}
	manifest, err := os.ReadFile(filepath.Join(dest, "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(manifest, []byte(goodImage)) {
		t.Fatalf("seeded manifest lacks the stamped image:\n%s", manifest)
	}
	// The seeded binary is itself runnable: it rejects empty stdin without a shell.
	run := exec.CommandContext(context.Background(), filepath.Join(dest, "collector"))
	run.Stdin = strings.NewReader("")
	if err := run.Run(); err == nil {
		t.Fatal("seeded collector accepted empty stdin")
	}
}

func TestSeedImageRefFlagWinsOverEnvironment(t *testing.T) {
	t.Parallel()

	envRef := "ghcr.io/env/cicd-run@sha256:" + strings.Repeat("e", 64)
	flagRef := "ghcr.io/flag/cicd-run@sha256:" + strings.Repeat("f", 64)
	run := func(t *testing.T, args []string, env string) (string, error) {
		t.Helper()
		dest := filepath.Join(t.TempDir(), "component")
		var out bytes.Buffer
		err := runSeed(append([]string{"--dest", dest}, args...), &out, func(key string) string {
			if key == seed.ImageRefEnv {
				return env
			}
			return ""
		})
		if err != nil {
			return "", err
		}
		manifest, readErr := os.ReadFile(filepath.Join(dest, "manifest.yaml"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		return string(manifest), nil
	}
	if got, err := run(t, nil, envRef); err != nil || !strings.Contains(got, envRef) {
		t.Fatalf("env only: err=%v, want the environment reference stamped", err)
	}
	if got, err := run(t, []string{"--image-ref", flagRef}, envRef); err != nil || !strings.Contains(got, flagRef) || strings.Contains(got, envRef) {
		t.Fatalf("flag and env: err=%v, want the flag to win", err)
	}
	if got, err := run(t, nil, ""); err != nil || !strings.Contains(got, strings.Repeat("0", 64)) {
		t.Fatalf("empty env: err=%v, want the repository placeholder unchanged", err)
	}
	if _, err := run(t, nil, "  "); err == nil {
		t.Fatal("a blank but non-empty environment reference must fail, not be ignored")
	}
	if _, err := run(t, nil, "not-a-digest-ref"); err == nil {
		t.Fatal("an invalid environment reference must fail, not be ignored")
	}
	if _, err := run(t, []string{"--image-ref", "ghcr.io/x:latest"}, envRef); err == nil {
		t.Fatal("an invalid flag reference must fail even when the environment is valid")
	}
	if _, err := run(t, []string{"--image", flagRef}, ""); err == nil {
		t.Fatal("the old --image flag must no longer be accepted")
	}
}
