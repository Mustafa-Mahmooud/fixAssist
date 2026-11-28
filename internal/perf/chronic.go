package perf

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourname/fixassist/internal/analytics"
)

// Pages that are slow without having got slower: a page that has always been
// slow has no "before" to regress from. Two rules, read from the raw
// measurements (30 days), so counts of visits, sessions and days are exact:
//
//   - server: the server takes the time. That doesn't depend on the
//     visitor's network or phone, so a few repeats are enough, even from one
//     visitor: time to first byte over ServerSlowMS for the typical (median)
//     visit, in at least ServerMinVisits visits in the last day.
//   - slow: the page is rated poor in the browser (loading, responsiveness
//     or layout shift), which depends on the visitor's device, so it needs a
//     pattern: p75 poor over at least SlowMinVisits visits from SlowMinSessions
//     sessions on SlowMinDays days, in the last 3 days.
const (
	ServerSlowMS    = 3000
	ServerMinVisits = 3
	ServerWindow    = 24 * time.Hour

	SlowMinVisits   = 20
	SlowMinSessions = 5
	SlowMinDays     = 2
	SlowWindow      = 72 * time.Hour
)

// Modes of a slowdown issue (perf_regressions.mode).
const (
	ModeRegression = "regression" // got slower than before
	ModeSlow       = "slow"       // rated poor for days
	ModeServer     = "server"     // the server takes seconds
)

// target is what a chronically slow page must get back under to be fixed:
// out of "poor" for browser metrics, under Google's poor line for the server.
func target(metric string) float64 {
	v, _ := analytics.VitalByName(metric)
	return v.Poor
}

// chronic finds this project's slow and server-slow pages.
func chronic(ctx context.Context, pool *pgxpool.Pool, projectID int64, now time.Time) ([]finding, error) {
	var out []finding

	// The server: median time to first byte per page, all devices.
	rows, err := pool.Query(ctx, `select coalesce(route, ''), count(*),
		  percentile_cont(0.5) within group (order by (props->>'v')::float8),
		  count(*) filter (where (props->>'v')::float8 > $3)
		from analytics_events
		where project_id = $1 and type = 'vital' and name = 'TTFB' and ts >= $2 and jsonb_typeof(props->'v') = 'number'
		group by 1`, projectID, now.Add(-ServerWindow), target("TTFB"))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f finding
		if err := rows.Scan(&f.route, &f.curN, &f.cur, &f.slow); err != nil {
			rows.Close()
			return nil, err
		}
		if f.curN < ServerMinVisits || f.cur < ServerSlowMS {
			continue
		}
		f.metric, f.device, f.mode = "TTFB", "all", ModeServer
		f.base = target("TTFB")
		f.w = window{since: now.Add(-ServerWindow)}
		out = append(out, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// The browser: p75 per page, metric and device over 3 days.
	rows, err = pool.Query(ctx, `select coalesce(route, ''), name, device, count(*), count(distinct session_id),
		  count(distinct date_trunc('day', ts at time zone 'UTC')),
		  percentile_cont(0.75) within group (order by (props->>'v')::float8)
		from analytics_events
		where project_id = $1 and type = 'vital' and name in ('LCP', 'INP', 'CLS') and device in ('mobile', 'desktop')
		  and ts >= $2 and jsonb_typeof(props->'v') = 'number'
		group by 1, 2, 3`, projectID, now.Add(-SlowWindow))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var f finding
		var sessions, days int64
		if err := rows.Scan(&f.route, &f.metric, &f.device, &f.curN, &sessions, &days, &f.cur); err != nil {
			rows.Close()
			return nil, err
		}
		if f.curN < SlowMinVisits || sessions < SlowMinSessions || days < SlowMinDays || rank(f.metric, f.cur) < 2 {
			continue
		}
		f.mode, f.base = ModeSlow, target(f.metric)
		f.w = window{since: now.Add(-SlowWindow)}
		out = append(out, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Slow visits, for the impact score (browser metrics; the server rule
	// counted them in SQL).
	for i, f := range out {
		if f.mode != ModeSlow {
			continue
		}
		v, _ := analytics.VitalByName(f.metric)
		if err := pool.QueryRow(ctx, `select count(*) from analytics_events
			where project_id = $1 and type = 'vital' and route = $2 and name = $3 and device = $4 and ts >= $5
			  and jsonb_typeof(props->'v') = 'number' and (props->>'v')::float8 > $6`,
			projectID, f.route, f.metric, f.device, f.w.since, v.Good).Scan(&out[i].slow); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rawStat is a page's current measure for verification: the median time to
// first byte (server) or the p75 (browser), from measurements since `since`.
func rawStat(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, projectID int64, mode, route, metric, device string, since time.Time) (value float64, n int64, err error) {
	pct := 0.75
	if mode == ModeServer {
		pct = 0.5
	}
	err = q.QueryRow(ctx, `select count(*), coalesce(percentile_cont($6::float8) within group (order by (props->>'v')::float8), 0)
		from analytics_events
		where project_id = $1 and type = 'vital' and route = $2 and name = $3 and ($4 = 'all' or device = $4) and ts >= $5
		  and jsonb_typeof(props->'v') = 'number'`, projectID, route, metric, device, since, pct).Scan(&n, &value)
	return value, n, err
}
