// Package updater installs newer nbdns releases from GitHub.
package updater

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/blang/semver"
	"github.com/rhysd/go-github-selfupdate/selfupdate"
)

// Updater checks one repository's releases.
type Updater struct {
	repository string
	api        *selfupdate.Updater
}

// New creates an updater for "owner/name". apiBaseURL is empty for github.com;
// tests point it at a local server.
func New(repository, apiBaseURL string) (*Updater, error) {
	// Releases used to be installed unverified: a truncated or altered download
	// would have replaced the resolver's binary. Every release now ships
	// <archive>.sha256 (see .goreleaser.yml) and installation requires it.
	api, err := selfupdate.NewUpdater(selfupdate.Config{Validator: archiveChecksum{}, EnterpriseBaseURL: apiBaseURL})
	if err != nil {
		return nil, err
	}
	return &Updater{repository: repository, api: api}, nil
}

// Latest returns the newest release available for this platform.
func (u *Updater) Latest() (version semver.Version, found bool, err error) {
	release, found, err := u.api.DetectLatest(u.repository)
	if err != nil || !found {
		return semver.Version{}, false, err
	}
	return release.Version, true, nil
}

// Apply replaces the executable at path with the latest release when it is
// newer than current. An older "latest" release never downgrades.
func (u *Updater) Apply(current semver.Version, path string) (installed semver.Version, updated bool, err error) {
	release, found, err := u.api.DetectLatest(u.repository)
	if err != nil || !found || !release.Version.GT(current) {
		return current, false, err
	}
	if err := u.api.UpdateTo(release, path); err != nil {
		return current, false, err
	}
	return release.Version, true, nil
}

// archiveChecksum verifies a release archive against its "<archive>.sha256"
// asset: the hex digest, optionally followed by the file name as sha256sum
// prints it. selfupdate.SHA2Validator is not used because it slices the asset
// without a length check and panics on a short file.
type archiveChecksum struct{}

func (archiveChecksum) Suffix() string { return ".sha256" }

func (archiveChecksum) Validate(archive, checksumFile []byte) error {
	fields := strings.Fields(string(checksumFile))
	if len(fields) == 0 || len(fields[0]) != sha256.Size*2 {
		return fmt.Errorf("sha256: malformed checksum file")
	}
	sum := sha256.Sum256(archive)
	if actual := hex.EncodeToString(sum[:]); !strings.EqualFold(actual, fields[0]) {
		return fmt.Errorf("sha256: checksum mismatch: archive is %s, release states %s", actual, fields[0])
	}
	return nil
}
