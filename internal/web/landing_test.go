package web_test

// The landing page at GET / is the one dashboard route that works without a
// database: auth.LoadSession returns early for an empty cookie, before it
// touches Postgres. So unlike the rest of app_test.go, these run in plain CI
// with no FIX_TEST_DATABASE_URL.

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yourname/fixassist/internal/auth"
	"github.com/yourname/fixassist/internal/web"
)

func landingApp() http.Handler {
	a := &web.App{
		Auth: &auth.Service{},
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	mux := http.NewServeMux()
	a.Register(mux)
	return mux
}

func TestLandingPageAnonymous(t *testing.T) {
	rec := httptest.NewRecorder()
	landingApp().ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	if rec.Code != 200 {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	// One URL, two answers, chosen by cookie.
	if v := rec.Header().Get("Vary"); !strings.Contains(v, "Cookie") {
		t.Errorf("Vary = %q, want it to contain Cookie", v)
	}
	// signedIn used to set these; homePage is not wrapped in it any more.
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Error("no Content-Security-Policy: the security headers were dropped with the signedIn wrapper")
	}

	body := rec.Body.String()
	for _, want := range []string{
		"Plain-language fixes for the errors in your app", // the real tagline, from login.html
		"Then it checks that the fix really worked",       // the real lead, from welcome.html
		"landing.css",
		"landing-boot.js", // must be present: it gates every hidden state
		"gsap.min.js",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("landing page is missing %q", want)
		}
	}
	// The landing page is not a dashboard page: it must not drag htmx and the
	// dashboard's JS onto a marketing page.
	for _, unwanted := range []string{"htmx.min.js", "app.js"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("landing page loads %q, which it should not", unwanted)
		}
	}
	// An unrendered action or a Go escaping failure would show up here.
	if strings.Contains(body, "{{") || strings.Contains(body, "ZgotmplZ") {
		t.Error("landing page has an unrendered template action or a failed escape")
	}
}

func TestLandingPageIgnoresUnusableCookie(t *testing.T) {
	// A cookie too long for auth.LoadSession to even hash. The front page must
	// still render: a broken cookie is not a reason to take the site down.
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: "fix_session", Value: strings.Repeat("x", 200)})
	rec := httptest.NewRecorder()
	landingApp().ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("GET / with a junk cookie = %d, want 200", rec.Code)
	}
}

func TestOtherPagesStillRedirectAnonymously(t *testing.T) {
	// Repurposing / must not have loosened anything else.
	for _, path := range []string{"/projects", "/admin"} {
		rec := httptest.NewRecorder()
		landingApp().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != http.StatusSeeOther {
			t.Errorf("GET %s = %d, want 303", path, rec.Code)
		}
		if loc := rec.Header().Get("Location"); loc != "/login" {
			t.Errorf("GET %s redirected to %q, want /login", path, loc)
		}
	}
}

// A signed-in visitor must still land on their apps, exactly as before the
// landing page took over GET /. Needs Postgres, so it uses app_test.go's
// fixture and skips without FIX_TEST_DATABASE_URL.
func TestRootRedirectsWhenSignedIn(t *testing.T) {
	f := setup(t)
	c, _ := f.signIn(t, "founder@example.com")
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := c.Get(f.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET / signed in = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/projects" {
		t.Errorf("GET / signed in redirected to %q, want /projects", loc)
	}
}

// "?landing" lets a signed-in person review the marketing page without
// signing out. Needs Postgres (it needs a real session to be worth testing).
func TestRootPreviewForSignedIn(t *testing.T) {
	f := setup(t)
	c, _ := f.signIn(t, "founder@example.com")
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := c.Get(f.srv.URL + "/?landing")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /?landing signed in = %d, want 200 (the landing page, not a redirect)", resp.StatusCode)
	}
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "Plain-language fixes for the errors in your app") {
		t.Error("GET /?landing did not render the landing page")
	}
}
