// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	collector "github.com/eshu-hq/eshu-collector-cicd-run"
	"github.com/eshu-hq/eshu-sdk/collector/seed"
)

// failingWriter reports a write failure so the seed report error path is
// observed through the shared SDK implementation.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("stdout closed") }

// TestSeedSDKContractPins pins the behaviour this collector relied on before
// seeding moved to the shared SDK package, so an SDK change that alters it
// fails here rather than in an init container.
func TestSeedSDKContractPins(t *testing.T) {
	t.Parallel()

	noEnv := func(string) string { return "" }

	t.Run("seeds binary and manifest and is idempotent", func(t *testing.T) {
		t.Parallel()
		dest := filepath.Join(t.TempDir(), "nested", "component")
		var first, second bytes.Buffer
		if err := runSeed([]string{"--dest", dest}, &first, noEnv); err != nil {
			t.Fatalf("runSeed() error = %v", err)
		}
		if err := runSeed([]string{"--dest", dest}, &second, noEnv); err != nil {
			t.Fatalf("re-run error = %v", err)
		}
		if !strings.Contains(first.String(), "seeded collector sha256:") || !strings.Contains(second.String(), "changed=false") {
			t.Fatalf("reports = %q then %q, want a seeded line and an unchanged second run", first.String(), second.String())
		}
		manifest, err := os.ReadFile(filepath.Join(dest, "manifest.yaml"))
		if err != nil || !bytes.Equal(manifest, collector.ManifestYAML) {
			t.Fatalf("seeded manifest differs from the embedded one (err %v)", err)
		}
		info, err := os.Stat(filepath.Join(dest, "collector"))
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("binary mode = %v (err %v), want 0755", info.Mode().Perm(), err)
		}
	})

	t.Run("stamps the reference literally", func(t *testing.T) {
		t.Parallel()
		ref := "reg.invalid/$1/${0}@sha256:" + strings.Repeat("b", 64)
		got, err := seed.StampImageRef(collector.ManifestYAML, ref)
		if err != nil || !bytes.Contains(got, []byte("image: "+ref+"\n")) {
			t.Fatalf("StampImageRef() err=%v, want a literal stamp:\n%s", err, got)
		}
	})

	t.Run("manifest stamping rejects what the pattern rejects", func(t *testing.T) {
		t.Parallel()
		if _, err := seed.ManifestFor(collector.ManifestYAML, "ghcr.io/x:latest"); !errors.Is(err, seed.ErrInvalidImageRef) {
			t.Fatalf("tag-only ref error = %v, want ErrInvalidImageRef", err)
		}
		if _, err := seed.ManifestFor([]byte("spec: {}\n"), goodImage); !errors.Is(err, seed.ErrManifestImage) {
			t.Fatalf("no-image manifest error = %v, want ErrManifestImage", err)
		}
		unchanged, err := seed.ManifestFor(collector.ManifestYAML, "")
		if err != nil || !bytes.Equal(unchanged, collector.ManifestYAML) {
			t.Fatalf("empty ref must leave the manifest untouched (err %v)", err)
		}
	})

	t.Run("usage mistakes wrap ErrUsage and write nothing", func(t *testing.T) {
		t.Parallel()
		dest := filepath.Join(t.TempDir(), "component")
		for name, args := range map[string][]string{
			"missing dest":   {},
			"stray argument": {"--dest", dest, "extra"},
			"old image flag": {"--dest", dest, "--image", goodImage},
		} {
			if err := runSeed(args, &bytes.Buffer{}, noEnv); !errors.Is(err, seed.ErrUsage) {
				t.Errorf("%s: error = %v, want ErrUsage", name, err)
			}
		}
		if _, err := os.Stat(dest); !os.IsNotExist(err) {
			t.Fatalf("usage failures must write nothing (stat error %v)", err)
		}
	})

	t.Run("invalid reference wraps ErrInvalidImageRef", func(t *testing.T) {
		t.Parallel()
		dest := filepath.Join(t.TempDir(), "component")
		err := runSeed([]string{"--dest", dest, "--image-ref", "not-a-digest-ref"}, &bytes.Buffer{}, noEnv)
		if !errors.Is(err, seed.ErrInvalidImageRef) {
			t.Fatalf("error = %v, want ErrInvalidImageRef", err)
		}
	})

	t.Run("a failing stdout writer surfaces the report error", func(t *testing.T) {
		t.Parallel()
		dest := filepath.Join(t.TempDir(), "component")
		if err := runSeed([]string{"--dest", dest}, failingWriter{}, noEnv); err == nil {
			t.Fatal("runSeed() with a failing stdout = nil, want the write error")
		}
	})
}
