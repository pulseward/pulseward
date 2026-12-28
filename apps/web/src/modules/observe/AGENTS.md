# Observe module (web)

API, search syntax, limits and alert semantics are on the server side, which applies here too:

@../../../../server/modules/observe/AGENTS.md

- Observe > Dashboards (`dashboards.tsx`: a Services section from spans, a card per instance, the instance page with "Open in Metrics" and "Create alert" per panel; the instance's project travels as `in=`, not as the project filter).
  - The service page shows its runtime/HTTP dashboards as cards; the Connect page's "Servers and infrastructure" panel has the Collector `host_metrics` config, `docker_stats`/`postgresql`/`mysql`/`redis`/`nginx` fragments (the last three with a pipeline of their own that sets `service.instance.id`), Traefik's `metrics.otlp` and the compose file (current component names: `otlp_http`, `host_metrics`, `resource_detection`; batching is the exporter's `sending_queue.batch` with `max_size: 8192`, not the deprecated `batch` processor, since the unbounded default makes batches of many databases or containers exceed the 8 MB body limit, which answers 413 and the Collector drops them).
- Compare to previous period: the web (`metricChart` + `LinesChart` `dashed`) draws them dashed in their series' colour, labelled "(previous)", from the Metrics page's and a dashboard's "Compare to previous period" switch (`compare=` in the URL; stacked panels never compare).
- Alerts (`alerts.tsx`): UI field "Alert per" and the list's firing groups; rules are created on the org-wide Alerts page with a project picker (`projectsWith("observe.alerts.manage")`, no project filter needed) and templates, or via "Create alert" on logs/traces/metrics (`?signal=&filters=&metric=&agg=&project=` opens the form prefilled).
  - The Traces page translates its trace-level filters with `traceAlertFilters` (`lib.tsx`): with `spanName`/`spanKind` it keeps those plus `service`/`status`/`attr` (one span matches them all) and drops `q`/`minDuration`.
  - Otherwise it sets `root=true` (span filter: root spans only; `root=false` = child spans; 422 otherwise) with `q`/`minDuration` and drops `service`/`status`/`attr`; dropped names travel as `dropped=` and the drawer names them
- `alertFilters` never copies `groupBy`, `log`, `at`, paging or the time range.
- The alerts page takes `?state=`, `?type=` and `?rule=`
- Inbox items link to `alerts?rule=<id>`.
- The trace page links to `/:org/errors/issues?q=trace:<id>` (only with `errors.overview.view` and Errors enabled; a link, no data read).
