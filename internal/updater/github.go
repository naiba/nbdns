package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"

	"github.com/blang/semver"
)

// Updater is scoped to one GitHub Releases endpoint.
type Updater struct {
	endpoint string
	token    string
	client   *http.Client
}

// New creates an updater for "owner/name". An alternate API URL is for local
// tests and never inherits the service's GitHub credentials.
func New(repository, apiBaseURL string) (*Updater, error) {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || repo == "" || strings.ContainsAny(repo, "/?#") || strings.ContainsAny(owner, "?#") {
		return nil, errors.New("invalid GitHub repository: expected owner/name")
	}
	var token string
	if apiBaseURL == "" {
		apiBaseURL = "https://api.github.com"
		token = os.Getenv("GITHUB_TOKEN")
	}
	base, err := url.Parse(apiBaseURL)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") || base.User != nil {
		return nil, errors.New("invalid release API URL")
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || (via[0].URL.Scheme == "https" && req.URL.Scheme != "https") {
			return errors.New("refusing release redirect")
		}
		// Asset redirects carry their own signed URL. Only the original API
		// origin may receive the service token and GitHub-specific headers.
		if !strings.EqualFold(req.URL.Host, base.Host) || req.URL.Scheme != base.Scheme {
			req.Header.Del("Authorization")
			req.Header.Del("X-GitHub-Api-Version")
		}
		return nil
	}}
	return &Updater{endpoint: base.JoinPath("repos", owner, repo, "releases").String(), token: token, client: client}, nil
}

type release struct {
	version           semver.Version
	archive, checksum int64
}

type releaseInfo struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		ID   int64  `json:"id"`
	} `json:"assets"`
}

// Only request release metadata and assets by ID. Do not follow URLs
// supplied by release notes or asset metadata.
func (u *Updater) request(ctx context.Context, path, mediaType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.endpoint+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "nbdns")
	req.Header.Set("Accept", mediaType)
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	if u.token != "" {
		req.Header.Set("Authorization", "Bearer "+u.token)
	}
	resp, err := u.client.Do(req)
	if err != nil {
		// A transport error can contain a signed download URL.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("fetch GitHub release: %w", err)
	}
	return resp, nil
}

// Select the highest stable version with a ZIP for this platform, then require
// its own checksum. Never fall back to an older release for a missing checksum.
func (u *Updater) latest(ctx context.Context) (*release, error) {
	resp, err := u.request(ctx, "", "application/vnd.github+json")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub releases returned HTTP %d", resp.StatusCode)
	}
	var releases []releaseInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&releases); err != nil {
		return nil, err
	}
	name := "nbdns_" + runtime.GOOS + "_" + runtime.GOARCH + ".zip"
	var best *release
	for _, r := range releases {
		if r.Draft || r.Prerelease {
			continue
		}
		version, err := semver.Parse(strings.TrimPrefix(r.Tag, "v"))
		if err != nil || len(version.Pre) > 0 || (best != nil && !version.GT(best.version)) {
			continue
		}
		candidate := &release{version: version}
		for _, a := range r.Assets {
			switch a.Name {
			case name:
				candidate.archive = a.ID
			case name + ".sha256":
				candidate.checksum = a.ID
			}
		}
		if candidate.archive > 0 {
			best = candidate
		}
	}
	if best != nil && best.checksum <= 0 {
		return nil, fmt.Errorf("missing checksum for %s", name)
	}
	return best, nil
}

func (u *Updater) asset(ctx context.Context, id, limit int64) ([]byte, error) {
	resp, err := u.request(ctx, fmt.Sprintf("/assets/%d", id), "application/octet-stream")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub release asset returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("release asset exceeds %d bytes", limit)
	}
	return data, nil
}
