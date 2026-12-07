package web_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/yourname/fixassist/internal/auth"
	"github.com/yourname/fixassist/internal/projects"
	"github.com/yourname/fixassist/internal/web"
)

// The global stop: staff only, a reason required, shown on /admin.
func TestAdminAutonomyStop(t *testing.T) {
	f := setup(t)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	as := &auth.Service{Pool: f.pool, Sender: f.mail, BaseURL: srv.URL}
	(&web.App{Pool: f.pool, Auth: as, Projects: &projects.Service{Pool: f.pool}, IngestBase: srv.URL, BaseURL: srv.URL,
		Staff: []string{"ops@example.com"}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Register(mux)
	signIn := func(email string) *http.Client {
		link, err := as.AdminLink(context.Background(), email)
		if err != nil {
			t.Fatal(err)
		}
		c := client(t)
		resp, _ := c.PostForm(srv.URL+"/auth/magic", url.Values{"token": {reToken.FindStringSubmatch(link)[1]}})
		body(t, resp)
		return c
	}
	csrfOf := func(c *http.Client, path string) string {
		resp, _ := c.Get(srv.URL + path)
		m := reCSRF.FindStringSubmatch(body(t, resp))
		if m == nil {
			t.Fatalf("no csrf on %s", path)
		}
		return m[1]
	}
	stopped := func() bool {
		var s bool
		_ = f.pool.QueryRow(context.Background(), "select autonomy_stopped from operator_settings").Scan(&s)
		return s
	}
	staff, founder := signIn("ops@example.com"), signIn("founder@example.com")
	post := func(c *http.Client, csrf string, v url.Values) (int, string) {
		v.Set("csrf", csrf)
		resp, _ := c.PostForm(srv.URL+"/admin/autonomy", v)
		return resp.StatusCode, body(t, resp)
	}

	// A founder can't reach it.
	if code, _ := post(founder, csrfOf(founder, "/projects"), url.Values{"stop": {"on"}, "reason": {"x"}}); code != 404 || stopped() {
		t.Errorf("founder stop: %d, stopped %v", code, stopped())
	}
	csrf := csrfOf(staff, "/admin")
	// A reason is required.
	if code, _ := post(staff, csrf, url.Values{"stop": {"on"}}); code != 400 || stopped() {
		t.Errorf("stop without a reason: %d", code)
	}
	if code, b := post(staff, csrf, url.Values{"stop": {"on"}, "reason": {"Investigating a <b>bad</b> merge"}}); code != 200 || !stopped() ||
		!strings.Contains(b, "Autonomy is stopped") || !strings.Contains(b, "Investigating a &lt;b&gt;bad&lt;/b&gt; merge") {
		t.Errorf("stop: %d stopped %v", code, stopped())
	}
	if code, b := post(staff, csrf, url.Values{"stop": {"off"}}); code != 200 || stopped() || !strings.Contains(b, "Autonomy is on") {
		t.Errorf("resume: %d stopped %v", code, stopped())
	}
}
