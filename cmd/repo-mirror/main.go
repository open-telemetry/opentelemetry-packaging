// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Command repo-mirror copies verified OBS repositories to an R2 bucket.
// Configuration comes from environment variables, with flag overrides.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/open-telemetry/opentelemetry-packaging/pkg/mirror"
)

func main() {
	log.SetFlags(0)
	config := mirror.ConfigFromEnv()
	fs := flag.NewFlagSet("repo-mirror", flag.ContinueOnError)
	mirror.MountConfigFlags(config, fs)
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Fatalf("error: %v", err)
	}
	if fs.NArg() != 0 {
		log.Fatal("error: unexpected positional arguments")
	}
	if err := config.Validate(); err != nil {
		log.Fatalf("error: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	logger := log.New(os.Stdout, "", 0)
	result, err := mirror.Run(ctx, *config, logger.Printf)
	if err != nil {
		log.Fatalf("error: %v", err)
	}
	if err := writeSummary(result); err != nil {
		log.Fatalf("error: %v", err)
	}
}

func writeSummary(result *mirror.Result) error {
	if err := result.WriteSummary(os.Stdout); err != nil {
		return err
	}
	if path := os.Getenv("GITHUB_STEP_SUMMARY"); path != "" {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return fmt.Errorf("opening job summary: %w", err)
		}
		return errors.Join(result.WriteSummary(file), file.Close())
	}
	return nil
}
