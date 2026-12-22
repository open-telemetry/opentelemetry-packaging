// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mirror

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func configEnv() map[string]string {
	return map[string]string{
		"MIRROR_ORIGIN":          "https://origin.example.org",
		"MIRROR_FALLBACK_ORIGIN": "https://fallback.example.org",
		"MIRROR_KEY_FINGERPRINT": strings.Repeat("A", 40),
		"MIRROR_BASE_URL":        "https://packages.example.org",
		"MIRROR_REPOS":           "debian,ubuntu,rpm",
		"MIRROR_SNAPSHOTS":       "10",
		"R2_ENDPOINT":            "https://private-account.example.org",
		"R2_BUCKET":              "packages",
		"R2_ACCESS_KEY_ID":       "test-access",
		"R2_SECRET_ACCESS_KEY":   "test-secret",
	}
}

func setConfigEnv(t *testing.T) {
	t.Helper()
	for key, value := range configEnv() {
		t.Setenv(key, value)
	}
	t.Setenv("MIRROR_DRY_RUN", "")
	t.Setenv("MIRROR_WAIT", "")
	t.Setenv("MIRROR_OBS_PROJECT", "home:example:stable")
	t.Setenv("OBS_USERNAME", "test-obs-user")
	t.Setenv("OBS_PASSWORD", "test-obs-password")
	t.Setenv("GITHUB_STEP_SUMMARY", "")
}

func parseTestConfig(args []string, stderr io.Writer) (*Config, error) {
	c := ConfigFromEnv()
	fs := flag.NewFlagSet("repo-mirror", flag.ContinueOnError)
	fs.SetOutput(stderr)
	MountConfigFlags(c, fs)
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() != 0 {
		return c, errors.New("unexpected positional arguments")
	}
	return c, c.Validate()
}

// TestConfigDefaultsAndEnvironment checks environment settings and the optional dry-run and wait defaults.
func TestConfigDefaultsAndEnvironment(t *testing.T) {
	setConfigEnv(t)
	c, err := parseTestConfig(nil, io.Discard)
	require.NoError(t, err)
	options, err := c.syncOptions()
	require.NoError(t, err)
	require.Equal(t, []string{"debian", "ubuntu", "rpm"}, options.Repositories)
	require.Equal(t, 10, options.Snapshots)
	require.False(t, options.DryRun)
	require.Zero(t, options.Wait)
	t.Setenv("MIRROR_DRY_RUN", "true")
	t.Setenv("MIRROR_WAIT", "20m")
	c, err = parseTestConfig(nil, io.Discard)
	require.NoError(t, err)
	options, err = c.syncOptions()
	require.NoError(t, err)
	require.True(t, options.DryRun)
	require.Equal(t, 20*time.Minute, options.Wait)
}

// TestConfigFlagsOverrideEnvironment checks that flags override environment values, including invalid defaults and an explicit false boolean.
func TestConfigFlagsOverrideEnvironment(t *testing.T) {
	setConfigEnv(t)
	t.Setenv("MIRROR_DRY_RUN", "invalid")
	t.Setenv("MIRROR_WAIT", "invalid")
	t.Setenv("MIRROR_SNAPSHOTS", "invalid")
	c, err := parseTestConfig([]string{
		"-origin", "https://other-origin.example.org", "-fallback-origin", "https://other-fallback.example.org",
		"-key-fingerprint", strings.Repeat("B", 40), "-base-url", "https://other-packages.example.org",
		"-endpoint", "https://other-account.example.org", "-bucket", "other-bucket", "-repos", "rpm",
		"-snapshots", "3", "-dry-run=false", "-wait", "1m",
	}, io.Discard)
	require.NoError(t, err)
	require.Equal(t, "https://other-origin.example.org", c.Origin)
	require.Equal(t, "https://other-fallback.example.org", c.FallbackOrigin)
	require.Equal(t, strings.Repeat("B", 40), c.KeyFingerprint)
	require.Equal(t, "https://other-packages.example.org", c.BaseURL)
	require.Equal(t, "https://other-account.example.org", c.Endpoint)
	require.Equal(t, "other-bucket", c.Bucket)
	options, err := c.syncOptions()
	require.NoError(t, err)
	require.Equal(t, []string{"rpm"}, options.Repositories)
	require.Equal(t, 3, options.Snapshots)
	require.Equal(t, time.Minute, options.Wait)
	require.False(t, options.DryRun)
	require.Equal(t, "test-access", c.AccessKeyID)
	require.Equal(t, "test-secret", c.SecretAccessKey)
}

// TestConfigReportsAllMissingSettings checks that one validation error names every missing required setting.
func TestConfigReportsAllMissingSettings(t *testing.T) {
	for key := range configEnv() {
		t.Setenv(key, "")
	}
	t.Setenv("MIRROR_DRY_RUN", "")
	t.Setenv("MIRROR_WAIT", "")
	_, err := parseTestConfig(nil, io.Discard)
	require.Error(t, err)
	for key := range configEnv() {
		require.Contains(t, err.Error(), key)
	}
	require.NotContains(t, err.Error(), "MIRROR_DRY_RUN")
	require.NotContains(t, err.Error(), "MIRROR_WAIT")
	require.NotContains(t, err.Error(), "OBS_")
}

// TestConfigWaitRequiresOBSSettings checks that only a publication wait requires the OBS project and credentials.
func TestConfigWaitRequiresOBSSettings(t *testing.T) {
	setConfigEnv(t)
	for _, key := range []string{"MIRROR_OBS_PROJECT", "OBS_USERNAME", "OBS_PASSWORD"} {
		t.Setenv(key, "")
	}
	_, err := parseTestConfig(nil, io.Discard)
	require.NoError(t, err)
	t.Setenv("MIRROR_WAIT", "20m")
	_, err = parseTestConfig(nil, io.Discard)
	require.Error(t, err)
	for _, key := range []string{"MIRROR_OBS_PROJECT", "OBS_USERNAME", "OBS_PASSWORD"} {
		require.ErrorContains(t, err, key)
	}
	c, err := parseTestConfig([]string{"-wait", "0s"}, io.Discard)
	require.NoError(t, err)
	require.Empty(t, c.OBSProject)
}

// TestConfigRejectsInvalidValues rejects invalid flag values, unsupported credential flags, and positional arguments.
func TestConfigRejectsInvalidValues(t *testing.T) {
	setConfigEnv(t)
	for _, args := range [][]string{
		{"-snapshots", "0"}, {"-snapshots", "bad"}, {"-wait", "-1s"}, {"-wait", "bad"},
		{"-dry-run=bad"}, {"-repos", "debian,debian"}, {"-repos", "../escape"}, {"-repos", "debian,,rpm"},
		{"-access-key", "not-supported"}, {"positional"},
	} {
		_, err := parseTestConfig(args, io.Discard)
		require.Error(t, err, args)
	}
}

// TestConfigHelpDoesNotRevealSecrets checks that help hides secret values and missing credentials stop execution before logging progress.
func TestConfigHelpDoesNotRevealSecrets(t *testing.T) {
	setConfigEnv(t)
	var help bytes.Buffer
	_, err := parseTestConfig([]string{"-h"}, &help)
	require.ErrorIs(t, err, flag.ErrHelp)
	for _, key := range []string{"R2_ENDPOINT", "R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY", "OBS_USERNAME", "OBS_PASSWORD"} {
		require.NotContains(t, help.String(), os.Getenv(key))
	}
	t.Setenv("R2_ACCESS_KEY_ID", "")
	var output bytes.Buffer
	_, err = Run(t.Context(), *ConfigFromEnv(), func(format string, args ...any) {
		fmt.Fprintf(&output, format, args...)
	})
	require.Error(t, err)
	require.Empty(t, output.String())
}

// TestConfigValidationReportsInvalidSettingsTogether checks that validation reports independent value errors together.
func TestConfigValidationReportsInvalidSettingsTogether(t *testing.T) {
	setConfigEnv(t)
	c := ConfigFromEnv()
	c.Snapshots = "0"
	c.Wait = "invalid"
	c.DryRun = "invalid"
	c.Endpoint = "file:///tmp/bucket"
	err := c.Validate()
	require.Error(t, err)
	for _, name := range []string{"MIRROR_SNAPSHOTS", "MIRROR_WAIT", "MIRROR_DRY_RUN", "R2_ENDPOINT"} {
		require.ErrorContains(t, err, name)
	}
}

// TestConfigFlagsUseSuppliedConfig checks that mounting flags uses the supplied config rather than rereading the environment.
func TestConfigFlagsUseSuppliedConfig(t *testing.T) {
	setConfigEnv(t)
	c := ConfigFromEnv()
	c.Origin = "https://configured.example.org"
	t.Setenv("MIRROR_ORIGIN", "https://later-environment.example.org")
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	MountConfigFlags(c, fs)
	require.NoError(t, fs.Parse(nil))
	require.Equal(t, "https://configured.example.org", c.Origin)
	require.NoError(t, c.Validate())
}
