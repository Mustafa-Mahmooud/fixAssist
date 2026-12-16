package web_test

import (
	"context"
	"fmt"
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

// Lists page instead of stopping: the issues list used to show at most 200.
// Page 2 has the rest, the total is the whole list, the tab is kept, and the
// agent's activity on Setup pages in the database too.
func TestPagination(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	as := &auth.Service{Pool: f.pool, Sender: f.mail, BaseURL: srv.URL}
	(&web.App{Pool: f.pool, Auth: as, Projects: &projects.Service{Pool: f.pool}, IngestBase: srv.URL, BaseURL: srv.URL,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}).Register(mux)
	link, err := as.AdminLink(ctx, "founder@example.com")
	if err != nil {
		t.Fatal(err)
	}
	founder := client(t)
	resp, _ := founder.PostForm(srv.URL+"/auth/magic", url.Values{"token": {reToken.FindStringSubmatch(link)[1]}})
	body(t, resp)
	var orgID int64
	_ = f.pool.QueryRow(ctx, "select m.org_id from memberships m join users u on u.id = m.user_id where u.email = 'founder@example.com'").Scan(&orgID)
	p, err := (&projects.Service{Pool: f.pool}).Create(ctx, projects.CreateParams{OrgID: orgID, Name: "shop", Agent: "cursor", Backend: "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("%s/projects/%d", srv.URL, p.ID)

	// 30 open issues, impact 30 down to 1: page 1 is #1–25, page 2 #26–30.
	for i := 1; i <= 30; i++ {
		if _, err := f.pool.Exec(ctx, `insert into issues (project_id, fingerprint, kind, signature, title, route, status, first_seen_at, last_seen_at, event_count, impact_score)
			values ($1, $2, 'js', 'sig', $3, '/', 'explained', now(), now(), 1, $4)`, p.ID, fmt.Sprintf("fp%d", i), fmt.Sprintf("Problem number %02d", i), 31-i); err != nil {
			t.Fatal(err)
		}
	}
	resp, _ = founder.Get(base + "/issues")
	b := body(t, resp)
	if !strings.Contains(b, "30 issues") || !strings.Contains(b, "Problem number 01") || !strings.Contains(b, "Problem number 25") || strings.Contains(b, "Problem number 26") {
		t.Errorf("issues page 1 is wrong")
	}
	if !strings.Contains(b, "1–25 of 30") || !strings.Contains(b, `href="?page=2#issues"`) {
		t.Errorf("issues page 1 has no pager")
	}
	resp, _ = founder.Get(base + "/issues?status=active&page=2")
	b = body(t, resp)
	if !strings.Contains(b, "Problem number 26") || !strings.Contains(b, "Problem number 30") || strings.Contains(b, "Problem number 25") || !strings.Contains(b, "26–30 of 30") {
		t.Errorf("issues page 2 is wrong")
	}
	// The tab is kept on the page links.
	if !strings.Contains(b, "status=active") {
		t.Errorf("issues page 2's links dropped the tab")
	}

	// The agent's actions on Setup page in the database: 12 actions, 10 a page.
	var sid int64
	if err := f.pool.QueryRow(ctx, `insert into agent_sessions (project_id, key_hash, expires_at) values ($1, 'k', now()) returning id`, p.ID).Scan(&sid); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 12; i++ {
		if _, err := f.pool.Exec(ctx, `insert into agent_actions (project_id, session_id, tool, reason, at) values ($1, $2, 'defer_issue', $3, now() - make_interval(mins => $4))`,
			p.ID, sid, fmt.Sprintf("Reason number %02d", i), i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.pool.Exec(ctx, "update projects set autofix_rule = 'agent' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	resp, _ = founder.Get(base + "/setup")
	b = body(t, resp)
	if !strings.Contains(b, "Reason number 01") || strings.Contains(b, "Reason number 11") || !strings.Contains(b, "1–10 of 12") {
		t.Errorf("agent actions page 1 is wrong")
	}
	resp, _ = founder.Get(base + "/setup?actions=2")
	b = body(t, resp)
	if !strings.Contains(b, "Reason number 11") || !strings.Contains(b, "Reason number 12") || strings.Contains(b, "Reason number 01") {
		t.Errorf("agent actions page 2 is wrong")
	}
}
