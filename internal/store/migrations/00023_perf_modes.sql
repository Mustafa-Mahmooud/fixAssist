-- +goose Up

-- Slowdown issues come from three rules (internal/perf):
--   regression: a page got slower than it was (baseline_p75 is "before");
--   slow:       a page has been rated poor for days, with no "before"
--               (baseline_p75 is the target: the edge of "poor");
--   server:     the server takes seconds to answer (TTFB median over
--               3 s in 3+ visits a day), even from one visitor, since it
--               doesn't depend on their network or phone (baseline_p75 is
--               the target).
alter table perf_regressions add column mode text not null default 'regression'
  check (mode in ('regression', 'slow', 'server'));
alter table perf_regressions drop constraint perf_regressions_metric_check;
alter table perf_regressions add constraint perf_regressions_metric_check check (metric in ('LCP', 'INP', 'CLS', 'TTFB'));

-- +goose Down
delete from issues where id in (select issue_id from perf_regressions where metric = 'TTFB');
alter table perf_regressions drop constraint perf_regressions_metric_check;
alter table perf_regressions add constraint perf_regressions_metric_check check (metric in ('LCP', 'INP', 'CLS'));
alter table perf_regressions drop column mode;
