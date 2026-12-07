package obs_test

// Runs only with FIX_TEST_DATABASE_URL (the schema is wiped).

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/yourname/fixassist/internal/obs"
	"github.com/yourname/fixassist/internal/store"
)

func TestAgentMetrics(t *testing.T) {
	url := os.Getenv("FIX_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("FIX_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	pool, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "drop schema public cascade; create schema public"); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx, pool, log); err != nil {
		t.Fatal(err)
	}
	m := obs.New(pool, log)
	scrape := func() string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/metrics", nil)
		req.RemoteAddr = "127.0.0.1:5000" // /metrics answers localhost (or a token) only
		m.Handler("").ServeHTTP(rec, req)
		return rec.Body.String()
	}
	out := scrape()
	for _, want := range []string{"fix_agent_sessions_24h 0", "fix_autonomy_stopped 0"} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics miss %q", want)
		}
	}
	if _, err := pool.Exec(ctx, "update operator_settings set autonomy_stopped = true"); err != nil {
		t.Fatal(err)
	}
	if out := scrape(); !strings.Contains(out, "fix_autonomy_stopped 1") {
		t.Error("the global stop isn't in the metrics")
	}
}
