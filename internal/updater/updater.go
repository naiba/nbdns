// Package updater installs newer nbdns releases from GitHub.
package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/blang/semver"
	"github.com/google/go-github/v93/github"
	"github.com/inconshreveable/go-update"
)

// Updater checks one repository's releases.
type Updater struct {
	owner, repo string
	api         *github.RepositoriesService
}

// Latest returns the newest release available for this platform.
func (u *Updater) Latest() (version semver.Version, found bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := u.latest(ctx)
	if err != nil || r == nil {
		return semver.Version{}, false, err
	}
	return r.version, true, nil
}

// Apply replaces the executable at path only with a newer, verified release.
func (u *Updater) Apply(current semver.Version, path string) (installed semver.Version, updated bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	r, err := u.latest(ctx)
	if err != nil || r == nil || !r.version.GT(current) {
		return current, false, err
	}
	checksum, err := u.asset(ctx, r.checksum, 4096)
	if err != nil {
		return current, false, err
	}
	archive, err := u.asset(ctx, r.archive, 64<<20)
	if err != nil {
		return current, false, err
	}
	if err := validateChecksum(archive, checksum); err != nil {
		return current, false, err
	}
	if err := install(archive, path); err != nil {
		return current, false, err
	}
	return r.version, true, nil
}

// Accept the hex digest alone or followed by the filename (sha256sum format).
func validateChecksum(archive, checksumFile []byte) error {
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

// Only stream the expected executable. The archive's paths never become
// filesystem destinations. Keep the same cross-platform replacement/rollback
// implementation previously used through go-github-selfupdate.
func install(archive []byte, path string) error {
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return err
	}
	name := "nbdns"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	for _, file := range reader.File {
		if file.Name != name {
			continue
		}
		if !file.Mode().IsRegular() || file.UncompressedSize64 == 0 || file.UncompressedSize64 > 128<<20 {
			return fmt.Errorf("invalid executable in release archive")
		}
		binary, err := file.Open()
		if err != nil {
			return err
		}
		defer binary.Close()
		return update.Apply(binary, update.Options{TargetPath: path})
	}
	return fmt.Errorf("missing %s in release archive", name)
}
