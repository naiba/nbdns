package filter

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type subscriptionTransport func(*http.Request) (int, string)

func (f subscriptionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	code, body := f(req)
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
}

func TestRetryOnlyFailedSubscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := map[string]*atomic.Int32{"/good": {}, "/flaky": {}, "/retry": {}}
		client := &http.Client{Transport: subscriptionTransport(func(req *http.Request) (int, string) {
			path := req.URL.Path
			n := calls[path].Add(1)
			if path == "/flaky" && n < 3 {
				return 503, ""
			}
			return 200, "||" + path[1:] + ".example^\n"
		})}
		dir := t.TempDir()
		if err := os.WriteFile(dir+"/local", []byte("||local.example^\n"), 0600); err != nil {
			t.Fatal(err)
		}
		m, err := NewManager(dir, []string{"local", "https://test.example/good", "https://test.example/flaky"}, client)
		if err != nil {
			t.Fatal(err)
		}
		if err := saveCache(m.sources[2].cachePath, []byte("||old.example^\n")); err != nil {
			t.Fatal(err)
		}
		if err := m.LoadInitial(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go m.Run(ctx, 24*time.Hour, nil)
		synctest.Wait()
		advance := func(d time.Duration, good, flaky int) {
			t.Helper()
			time.Sleep(d)
			synctest.Wait()
			if int(calls["/good"].Load()) != good || int(calls["/flaky"].Load()) != flaky {
				t.Fatalf("after %v: good=%d flaky=%d, want good=%d flaky=%d", d, calls["/good"].Load(), calls["/flaky"].Load(), good, flaky)
			}
		}
		advance(29*time.Second, 1, 1)
		if !m.Blocked("old.example") || !m.Blocked("good.example") || !m.Snapshot().Sources[2].FromCache {
			t.Fatal("lost cached list")
		}
		advance(time.Second, 1, 2)
		advance(119*time.Second, 1, 2)
		advance(time.Second, 1, 3)
		if m.Blocked("old.example") || !m.Blocked("flaky.example") || !m.Blocked("good.example") || !m.Blocked("local.example") || m.Snapshot().Sources[2].LastError != "" {
			t.Fatalf("recovery: %+v", m.Snapshot())
		}
		advance(24*time.Hour-151*time.Second, 1, 3)
		advance(time.Second, 2, 4)
	})
}

func TestDomainListRetryWithoutInitialCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := map[string]*atomic.Int32{"/good": {}, "/flaky": {}, "/retry": {}}
		client := &http.Client{Transport: subscriptionTransport(func(req *http.Request) (int, string) {
			path := req.URL.Path
			n := calls[path].Add(1)
			if path == "/retry" && n == 1 {
				return 502, ""
			}
			return 200, "server=/" + path[1:] + ".example/192.0.2.1\n"
		})}
		m, err := NewDomainListManager(t.TempDir(), []string{"https://test.example/good", "https://test.example/retry"}, client)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go m.Run(ctx, time.Hour, nil)
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if !m.Contains("good.example") || !m.Contains("retry.example") || int(calls["/good"].Load()) != 1 || int(calls["/retry"].Load()) != 2 {
			t.Fatalf("good=%d retry=%d status=%+v", calls["/good"].Load(), calls["/retry"].Load(), m.Snapshot())
		}
	})
}

func TestSubscriptionRetryLimits(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		interval time.Duration
		want     int
	}{
		{"persistent", 503, 24 * time.Hour, 4},
		{"disabled", 503, -1, 1},
		{"permanent", 404, 24 * time.Hour, 1},
		{"short", 503, 10 * time.Minute, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var count atomic.Int32
				client := &http.Client{Transport: subscriptionTransport(func(*http.Request) (int, string) {
					count.Add(1)
					return tc.code, ""
				})}
				m, err := NewManager(t.TempDir(), []string{"https://test.example/list"}, client)
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(t.Context())
				go m.Run(ctx, tc.interval, nil)
				time.Sleep(15 * time.Minute)
				cancel()
				synctest.Wait()
				time.Sleep(24 * time.Hour)
				if got := int(count.Load()); got != tc.want {
					t.Fatalf("requests=%d, want %d", got, tc.want)
				}
			})
		})
	}
}
