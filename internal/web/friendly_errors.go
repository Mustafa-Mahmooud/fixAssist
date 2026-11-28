package web

import (
	"bytes"
	"net/http"
	"strings"
)

// FriendlyErrors turns the plain-text 404 and 5xx bodies of http.NotFound
// and http.Error into a branded page (Rivet scratching his head) for people
// browsing the dashboard. API, ingest, htmx and non-browser requests keep
// the original response untouched.
func FriendlyErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("HX-Request") != "" ||
			!strings.Contains(r.Header.Get("Accept"), "text/html") || strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(&friendlyWriter{ResponseWriter: w}, r)
	})
}

type friendlyWriter struct {
	http.ResponseWriter
	replaced bool // the original body is swallowed: ours was written instead
	wrote    bool
}

func (f *friendlyWriter) WriteHeader(code int) {
	if f.wrote {
		return
	}
	f.wrote = true
	ct := f.Header().Get("Content-Type")
	if (code == http.StatusNotFound || code >= 500) && (ct == "" || strings.HasPrefix(ct, "text/plain")) {
		f.replaced = true
		heading, text := "We couldn't find that page", "The link may be old, or the page was moved or deleted. Rivet looked everywhere."
		if code >= 500 {
			heading, text = "Something went wrong on our side", "Rivet's on it. Try again in a minute; if it keeps happening, the problem is ours, not your app's."
		}
		var buf bytes.Buffer
		if err := pages["error"].ExecuteTemplate(&buf, "layout", page{Title: heading, Data: map[string]string{"Heading": heading, "Text": text}}); err == nil {
			h := f.Header()
			h.Del("Content-Length")
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("X-Content-Type-Options", "nosniff")
			f.ResponseWriter.WriteHeader(code)
			_, _ = buf.WriteTo(f.ResponseWriter)
			return
		}
		f.replaced = false
	}
	f.ResponseWriter.WriteHeader(code)
}

func (f *friendlyWriter) Write(b []byte) (int, error) {
	if !f.wrote {
		f.WriteHeader(http.StatusOK)
	}
	if f.replaced {
		return len(b), nil
	}
	return f.ResponseWriter.Write(b)
}

// Flush keeps streaming responses working through the wrapper.
func (f *friendlyWriter) Flush() {
	if fl, ok := f.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

// Unwrap lets http.ResponseController reach the real writer.
func (f *friendlyWriter) Unwrap() http.ResponseWriter { return f.ResponseWriter }
