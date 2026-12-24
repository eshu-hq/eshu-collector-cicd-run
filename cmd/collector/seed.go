// SPDX-License-Identifier: MIT
// Copyright (c) 2025-2026 eshu-hq

package main

import (
	"errors"
	"io"
	"os"

	collector "github.com/eshu-hq/eshu-collector-cicd-run"
	"github.com/eshu-hq/eshu-sdk/collector/seed"
)

// runSeed implements `collector seed --dest DIR [--image-ref REF@sha256:DIGEST]`.
// It installs this binary (mode 0755) and the embedded manifest (mode 0644)
// into DIR through the shared SDK seed package, which owns argument parsing,
// image-reference validation and stamping, and the atomic idempotent install.
// --image-ref, or COLLECTOR_IMAGE_REF when the flag is absent, stamps the
// digest-pinned image the operator deployed into the manifest's artifact
// entry; a malformed reference fails before any file is written and is never
// echoed.
func runSeed(args []string, stdout io.Writer, getenv func(string) string) error {
	executable, err := os.Executable()
	if err != nil {
		return errors.New("seed: resolve own executable")
	}
	return seed.Run(args, stdout, getenv, executable, collector.ManifestYAML)
}
