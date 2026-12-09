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
	"path/filepath"
	"strings"
	"syscall"

	"github.com/open-telemetry/opentelemetry-packaging/pkg/mirror"
)

func main() {
	log.SetFlags(0)
	config := mirror.ConfigFromEnv()
	fs := flag.NewFlagSet("repo-mirror", flag.ContinueOnError)
	mirror.MountConfigFlags(config, fs)
	renderSite := fs.String("render-site", "", "Write the landing pages for MIRROR_BASE_URL and MIRROR_REPOS to this directory and exit, without network access")
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Fatalf("error: %v", err)
	}
	if fs.NArg() != 0 {
		log.Fatal("error: unexpected positional arguments")
	}
	if *renderSite != "" {
		if err := writeSite(*renderSite, config); err != nil {
			log.Fatalf("error: %v", err)
		}
		return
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

// writeSite renders the landing pages for local review, at the paths they
// have in the bucket.
func writeSite(dir string, config *mirror.Config) error {
	var repos []string
	for repo := range strings.SplitSeq(config.Repositories, ",") {
		repos = append(repos, strings.TrimSpace(repo))
	}
	pages, err := mirror.SitePages(config.BaseURL, repos)
	if err != nil {
		return err
	}
	for key, data := range pages {
		path := filepath.Join(dir, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return err
		}
		log.Printf("wrote %s", path)
	}
	return nil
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
