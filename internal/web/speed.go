package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/yourname/fixassist/internal/analytics"
	"github.com/yourname/fixassist/internal/store/db"
)

// speedPage is the Speed screen: Core Web Vitals (p75) for the whole app
// and each page, measured in visitors' browsers, for all devices or one.
func (a *App) speedPage(w http.ResponseWriter, r *http.Request) {
	p, ok := a.project(w, r)
	if !ok {
		return
	}
	rng := rangeFrom(r)
	device := r.URL.Query().Get("device")
	if device != "mobile" && device != "desktop" {
		device = ""
	}
	site, pages, err := analytics.Speed(r.Context(), a.Pool, p.ID, rng.From.Time, rng.To.Time, device)
	if err != nil {
		a.fail(w, err)
		return
	}
	shown, pg := pageSlice(r, "page", pages, RowsPerPage, "speed-pages", false)
	a.render(w, 200, "speed", page{Title: "Speed", Session: sessionFrom(r), Data: map[string]any{
		"Project": p, "Range": rng, "Device": device, "Site": site, "Pages": shown, "PagesPager": pg,
		"Vitals": analytics.Vitals[:3], "More": analytics.Vitals[3:], "MinSamples": analytics.MinVitalSamples,
	}})
}

// vitalText is a p75 as founders read it: "1.6 s", "450 ms", "0.08", or
// "—" when there are too few measurements.
func vitalText(metric string, s analytics.VitalStat) string {
	if s.Rating == "" {
		return "—"
	}
	switch {
	case metric == "CLS":
		return fmt.Sprintf("%.2f", s.P75)
	case s.P75 >= 1000:
		return fmt.Sprintf("%.1f s", s.P75/1000)
	}
	return fmt.Sprintf("%.0f ms", s.P75)
}

// vitalClass is a rating's badge style.
func vitalClass(rating string) string {
	switch rating {
	case "good":
		return "fixed"
	case "needs-improvement":
		return "explained"
	case "poor":
		return "open"
	}
	return "ignored"
}

// vitalWord is a rating in words.
func vitalWord(rating string) string {
	switch rating {
	case "good":
		return "Good"
	case "needs-improvement":
		return "Needs work"
	case "poor":
		return "Poor"
	}
	return "Too few visits"
}

// perfView is a slowdown's before-and-after on its issue page.
type perfView struct {
	Metric, Label, Device, Before, Now, Good, Rating string
	Mode                                             string // regression, slow or server
	BeforeN, NowN                                    int64
	Release, Since                                   string
	Element, Source                                  string
	Breakdown                                        []string
}

// perfIssueView loads what a slowdown issue is about.
func (a *App) perfIssueView(r *http.Request, issueID int64) (*perfView, error) {
	reg, err := db.New(a.Pool).GetPerfRegression(r.Context(), issueID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, _ := analytics.VitalByName(reg.Metric)
	stat := func(x float64) analytics.VitalStat { return analytics.VitalStat{P75: x, Rating: v.Rating(x)} }
	pv := &perfView{
		Metric: reg.Metric, Label: v.Label, Device: map[string]string{"mobile": "Phones", "desktop": "Computers", "all": "All devices"}[reg.Device], Mode: reg.Mode,
		Before: vitalText(reg.Metric, stat(reg.BaselineP75)), Now: vitalText(reg.Metric, stat(reg.CurrentP75)),
		Good: vitalText(reg.Metric, stat(v.Good)), Rating: v.Rating(reg.CurrentP75),
		BeforeN: reg.BaselineN, NowN: reg.CurrentN, Release: reg.CurrentRelease, Since: ago(reg.Since.Time),
		Element: reg.Element, Source: reg.Source,
	}
	var b map[string]float64
	_ = json.Unmarshal(reg.Breakdown, &b)
	names := map[string]string{"ttfb": "Server response", "rld": "Before the download", "rlt": "Download", "erd": "Render",
		"id": "Input delay", "pd": "Handler", "prd": "Drawing"}
	for _, k := range []string{"ttfb", "rld", "rlt", "erd", "id", "pd", "prd"} {
		if x, ok := b[k]; ok {
			pv.Breakdown = append(pv.Breakdown, fmt.Sprintf("%s %s", names[k], vitalText("LCP", analytics.VitalStat{P75: x, Rating: "good"})))
		}
	}
	return pv, nil
}
