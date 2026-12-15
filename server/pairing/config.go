// Package pairing is the pairing service built into the server. It hands out
// short-lived, single-use pairing codes for agent credentials and renders the
// installer, update and uninstall scripts of the agent. Optionally it also
// serves the release archives of the agent, so machines that are paired need
// to reach nothing but this server.
//
// The installer scripts come from the ProxiPort pairing service
// (github.com/proximile/proxiport-pairing, AGPL-3.0-or-later).
package pairing

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"time"
)

const (
	// DefaultCodeTTL is how long a pairing code can be redeemed.
	DefaultCodeTTL = 5 * time.Minute
	// MaxCodeTTL bounds code_ttl: a code carries a live agent credential.
	MaxCodeTTL = time.Hour
	// DefaultReleaseRepo is the GitHub repository the agent is downloaded from
	// when this server holds no release of its own.
	DefaultReleaseRepo = "hyasarsoy/pandora"
	// DefaultReleasesDirName is the directory below the data directory that
	// holds the releases served by this server.
	DefaultReleasesDirName = "releases"
)

var repoRegex = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

type Config struct {
	// Enabled turns on the built-in pairing service. When it is off, the
	// server forwards deposits to server.pairing_url, if one is set.
	Enabled bool `mapstructure:"enabled"`
	// CodeTTL is how long a pairing code can be redeemed.
	CodeTTL time.Duration `mapstructure:"code_ttl"`
	// ReleasesDir holds the agent releases this server serves, one directory
	// per release tag with the files of the GitHub release in it. Empty means
	// <data_dir>/releases.
	ReleasesDir string `mapstructure:"releases_dir"`
	// ReleaseTag is the release to install. Empty means the newest release in
	// ReleasesDir or, when there is none, the latest release on GitHub.
	ReleaseTag string `mapstructure:"release_tag"`
	// ReleaseRepo is the GitHub repository the agent is downloaded from when
	// ReleasesDir holds no release. Its release workflow must have signed the
	// checksums of the release.
	ReleaseRepo string `mapstructure:"release_repo"`
}

// ParseAndValidate checks the settings and fills in the defaults that depend
// on the data directory.
func (c *Config) ParseAndValidate(dataDir string) error {
	if !c.Enabled {
		return nil
	}
	if c.CodeTTL == 0 {
		c.CodeTTL = DefaultCodeTTL
	}
	if c.CodeTTL < time.Minute || c.CodeTTL > MaxCodeTTL {
		return fmt.Errorf("pairing.code_ttl must be between %s and %s", time.Minute, MaxCodeTTL)
	}
	if c.ReleasesDir == "" {
		if dataDir == "" {
			return errors.New("pairing.releases_dir must be set when server.data_dir is empty")
		}
		c.ReleasesDir = filepath.Join(dataDir, DefaultReleasesDirName)
	}
	if c.ReleaseTag != "" && !tagRegex.MatchString(c.ReleaseTag) {
		return fmt.Errorf("pairing.release_tag %q is not a release tag like v1.2.3", c.ReleaseTag)
	}
	if c.ReleaseRepo == "" {
		c.ReleaseRepo = DefaultReleaseRepo
	}
	if !repoRegex.MatchString(c.ReleaseRepo) {
		return fmt.Errorf("pairing.release_repo %q must look like owner/repository", c.ReleaseRepo)
	}
	return nil
}
