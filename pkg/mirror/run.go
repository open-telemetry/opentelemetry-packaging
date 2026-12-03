// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"context"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/obs"
)

// Run validates the supplied config and synchronizes the repositories.
// The caller supplies progress logging and handles the returned summary.
func Run(ctx context.Context, config Config, logf func(string, ...any)) (*Result, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	source, err := NewSource(config.Origin, config.FallbackOrigin, config.KeyFingerprint)
	if err != nil {
		return nil, err
	}
	store, err := NewS3Store(config.S3StoreConfig)
	if err != nil {
		return nil, err
	}
	options, err := config.syncOptions()
	if err != nil {
		return nil, err
	}
	source.Logf = logf
	options.Logf = logf
	if options.Wait > 0 {
		client := obs.NewClient(obs.DefaultAPIURL, config.OBSUsername, config.OBSPassword)
		client.Logf = logf
		options.Publication = &OBSPublicationState{Client: client, Project: config.OBSProject}
	}
	return Sync(ctx, source, store, options)
}
