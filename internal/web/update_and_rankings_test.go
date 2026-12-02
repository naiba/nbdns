package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/naiba/nbdns/internal/stats"
	"github.com/naiba/nbdns/pkg/logger"
)

func postJSON(t *testing.T, mux *http.ServeMux, path string, into any) int {
	t.Helper()
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, nil))
	if err := json.Unmarshal(response.Body.Bytes(), into); err != nil {
		t.Fatalf("%s: %v in %q", path, err, response.Body)
	}
	return response.Code
}

// "检查更新" used to install the update and restart while always answering
// that no update existed. Checking must only report; installing is separate.
func TestCheckUpdateReportsWithoutInstalling(t *testing.T) {
	updates := make(chan struct{}, 1)
	h := NewHandler(stats.NewStats(), "2.0.0", updates, logger.New(false))
	latest, newer, failure := "2.1.0", true, error(nil)
	h.SetLatestVersion(func() (string, bool, error) { return latest, newer, failure })
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	var got UpdateCheckResponse
	if code := postJSON(t, mux, "/api/check-update", &got); code != http.StatusOK || !got.HasUpdate || got.CurrentVersion != "2.0.0" || got.LatestVersion != "2.1.0" {
		t.Errorf("newer release: status %d, %+v", code, got)
	}
	latest, newer = "2.0.0", false
	if code := postJSON(t, mux, "/api/check-update", &got); code != http.StatusOK || got.HasUpdate || got.LatestVersion != "2.0.0" {
		t.Errorf("up to date: status %d, %+v", code, got)
	}
	failure = errors.New("release has no checksum")
	if code := postJSON(t, mux, "/api/check-update", &got); code != http.StatusBadGateway || got.HasUpdate || got.Message == "" {
		t.Errorf("failed check: status %d, %+v", code, got)
	}
	if len(updates) != 0 {
		t.Fatalf("checking installed an update")
	}

	var started UpdateResponse
	for range 2 { // A second request while one is pending is not an error.
		if code := postJSON(t, mux, "/api/update", &started); code != http.StatusOK || !started.Started || started.Message == "" {
			t.Errorf("update: status %d, %+v", code, started)
		}
	}
	if len(updates) != 1 {
		t.Errorf("update signals = %d, want 1", len(updates))
	}
}

func TestCheckUpdateOnDevelopmentBuild(t *testing.T) {
	h := NewHandler(stats.NewStats(), "", make(chan struct{}, 1), logger.New(false))
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	var got UpdateCheckResponse
	if code := postJSON(t, mux, "/api/check-update", &got); code != http.StatusOK || got.HasUpdate || got.Message == "" {
		t.Errorf("development build: status %d, %+v", code, got)
	}
}

func TestStatsEndpointSelectsRankings(t *testing.T) {
	recorder := stats.NewStats()
	recorder.RecordQuery()
	for range 3 {
		recorder.RecordClientQuery("192.0.2.10", "shared.example.")
	}
	recorder.RecordClientQuery("192.0.2.20", "shared.example.")
	recorder.RecordClientQuery("192.0.2.20", "other.example.")
	h := NewHandler(recorder, "", make(chan struct{}, 1), logger.New(false))
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	get := func(target string) (int, stats.StatsSnapshot) {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, target, nil))
		var snapshot stats.StatsSnapshot
		if response.Code == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
				t.Fatalf("%s: %v", target, err)
			}
		}
		return response.Code, snapshot
	}

	if code, full := get("/api/stats"); code != http.StatusOK || full.RankingWindow != stats.Window24h || len(full.TopDomains) != 2 || full.TopDomains[0].Count != 4 {
		t.Errorf("default: status %d, %+v", code, full.Rankings)
	}
	if code, week := get("/api/stats?window=7d"); code != http.StatusOK || week.RankingWindow != stats.Window7d || len(week.TopDomains) != 2 {
		t.Errorf("7d: status %d, %+v", code, week.Rankings)
	}
	if code, light := get("/api/stats?rankings=0"); code != http.StatusOK || len(light.TopDomains) != 0 || len(light.TopClients) != 0 || light.Queries.Total != 1 {
		t.Errorf("light: status %d, %+v", code, light.Rankings)
	}
	code, client := get("/api/stats?client=192.0.2.20")
	if code != http.StatusOK || client.RankingClient != "192.0.2.20" || len(client.TopDomains) != 2 || client.TopDomains[0].Count != 1 || len(client.TopClients) != 1 {
		t.Errorf("client: status %d, %+v", code, client.Rankings)
	}
	if code, _ := get("/api/stats?window=30d"); code != http.StatusBadRequest {
		t.Errorf("unknown window status = %d", code)
	}
}

func TestVersionReportsFinishedUpdateAttempts(t *testing.T) {
	h := NewHandler(stats.NewStats(), "2.0.0", make(chan struct{}, 1), logger.New(false))
	attempts, failure := uint64(0), ""
	h.SetUpdateStatus(func() (uint64, string) { return attempts, failure })
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	get := func() VersionResponse {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/version", nil))
		var got VersionResponse
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := get(); got.Version != "2.0.0" || got.UpdateAttempts != 0 || got.UpdateError != "" {
		t.Errorf("before any attempt: %+v", got)
	}
	attempts, failure = 1, "sha256: checksum mismatch"
	if got := get(); got.UpdateAttempts != 1 || got.UpdateError != "sha256: checksum mismatch" {
		t.Errorf("after a failed attempt: %+v", got)
	}
}
