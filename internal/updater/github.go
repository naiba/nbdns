package updater

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"

	"github.com/blang/semver"
	"github.com/google/go-github/v93/github"
)

// Keep the version override local to the GitHub API. The SDK follows signed
// asset redirects with a separate, unauthenticated HTTP client.
type apiTransport struct{ base http.RoundTripper }

func (t apiTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	next := req.Clone(req.Context())
	next.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	return t.base.RoundTrip(next)
}

// New creates an updater for "owner/name". Tests can supply a local API URL.
func New(repository, apiBaseURL string) (*Updater, error) {
	owner, repo, ok := strings.Cut(repository, "/")
	if !ok || owner == "" || repo == "" || strings.ContainsAny(repo, "/?#") || strings.ContainsAny(owner, "?#") {
		return nil, fmt.Errorf("invalid GitHub repository: expected owner/name")
	}
	opts := []github.ClientOptionsFunc{github.WithTransport(apiTransport{http.DefaultTransport})}
	if apiBaseURL != "" {
		opts = append(opts, github.WithURLs(&apiBaseURL, nil))
	} else if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		opts = append(opts, github.WithAuthToken(token))
	}
	client, err := github.NewClient(opts...)
	if err != nil {
		return nil, err
	}
	return &Updater{owner: owner, repo: repo, api: client.Repositories}, nil
}

type release struct {
	version           semver.Version
	archive, checksum int64
}

// Select the highest stable version with a ZIP for this platform, then require
// its own checksum. Never fall back to an older release for a missing checksum.
func (u *Updater) latest(ctx context.Context) (*release, error) {
	releases, resp, err := u.api.ListReleases(ctx, u.owner, u.repo, nil)
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	name := "nbdns_" + runtime.GOOS + "_" + runtime.GOARCH + ".zip"
	var best *release
	for _, r := range releases {
		if r.GetDraft() || r.GetPrerelease() {
			continue
		}
		version, err := semver.Parse(strings.TrimPrefix(r.GetTagName(), "v"))
		if err != nil || len(version.Pre) > 0 || (best != nil && !version.GT(best.version)) {
			continue
		}
		candidate := &release{version: version}
		for _, a := range r.Assets {
			switch a.GetName() {
			case name:
				candidate.archive = a.GetID()
			case name + ".sha256":
				candidate.checksum = a.GetID()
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
	body, _, err := u.api.DownloadReleaseAsset(ctx, u.owner, u.repo, id, http.DefaultClient)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("release asset exceeds %d bytes", limit)
	}
	return data, nil
}
