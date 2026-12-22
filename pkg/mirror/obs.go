// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"context"
	"fmt"
	"slices"

	"github.com/open-telemetry/opentelemetry-packaging/packaging/obs"
)

// PublicationState reports the repositories an origin has yet to publish.
// The download server cannot tell a finished release from one in progress,
// because each repository publishes on its own; the build service can.
type PublicationState interface {
	// Unpublished returns a description of every repository and
	// architecture that is not yet published, or none once all are.
	Unpublished(ctx context.Context, repositories []string) ([]string, error)
}

// OBSPublicationState asks the Open Build Service for the state of the
// repositories of the project that the origin serves.
type OBSPublicationState struct {
	Client  *obs.Client
	Project string
}

// Unpublished lists repository/arch pairs that are not published, or that OBS
// has marked dirty because a release changed them since. A configured
// repository missing from the project is an error, not something to wait for.
func (s *OBSPublicationState) Unpublished(ctx context.Context, repositories []string) ([]string, error) {
	results, err := s.Client.RepositoryStates(ctx, s.Project)
	if err != nil {
		return nil, fmt.Errorf("reading the repository states of %s: %w", s.Project, err)
	}
	found := make(map[string]bool)
	var pending []string
	for _, result := range results {
		if !slices.Contains(repositories, result.Repository) {
			continue
		}
		found[result.Repository] = true
		if result.State != "published" || result.Dirty {
			state := result.State
			if result.Dirty {
				state += ", dirty"
			}
			pending = append(pending, fmt.Sprintf("%s/%s (%s)", result.Repository, result.Arch, state))
		}
	}
	for _, repo := range repositories {
		if !found[repo] {
			return nil, fmt.Errorf("OBS project %s has no repository %q", s.Project, repo)
		}
	}
	slices.Sort(pending)
	return pending, nil
}
