package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFriendlyErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "internal error", 500) })
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(404)
		_, _ = io.WriteString(w, "<p>our own 404</p>")
	})
	h := FriendlyErrors(mux)
	get := func(path string, hdr map[string]string) (int, string) {
		req := httptest.NewRequest("GET", path, nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	browser := map[string]string{"Accept": "text/html,application/xhtml+xml"}

	if code, b := get("/nope", browser); code != 404 || !strings.Contains(b, "find that page") || !strings.Contains(b, "m-oops") {
		t.Errorf("browser 404: %d %.200s", code, b)
	}
	if code, b := get("/boom", browser); code != 500 || !strings.Contains(b, "Something went wrong on our side") {
		t.Errorf("browser 500: %d %.200s", code, b)
	}
	if code, b := get("/page", browser); code != 404 || b != "<p>our own 404</p>" {
		t.Errorf("an HTML 404 must pass through: %d %q", code, b)
	}
	if code, b := get("/nope", map[string]string{"Accept": "application/json"}); code != 404 || strings.Contains(b, "<html") {
		t.Errorf("API 404 must stay plain: %d %q", code, b)
	}
	htmx := map[string]string{"Accept": "text/html", "HX-Request": "true"}
	if code, b := get("/boom", htmx); code != 500 || strings.Contains(b, "<html") {
		t.Errorf("htmx 500 must stay plain: %d %q", code, b)
	}
}
