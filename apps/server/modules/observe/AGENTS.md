# Observe module (server)

OTLP backend (logs, traces, metrics), alerts, dashboards. The shared module contract is in `apps/server/modules/AGENTS.md`, the UI in `apps/web/src/modules/observe/AGENTS.md`.

## Ingest

- OTLP/HTTP backend (`/ingest/observe/v1/{logs,traces,metrics}`, protobuf and JSON, gzip) and OTLP/gRPC without a gRPC library (`grpc.go`: unary framing and status trailers over the same `export()`), mounted with `IngestAt` at the absolute gRPC paths (`/opentelemetry.proto.collector.<signal>.v1.<Service>/Export`), so an OTLP/gRPC exporter pointed at the server address reaches them directly (the server speaks cleartext HTTP/2; a TLS proxy in front must forward HTTP/2, e.g. h2c, to the backend).
- Other formats (`ingest_other.go`, through the same `export()` limits): JSON/NDJSON logs (`/v1/json`), Elasticsearch `_bulk`, Loki push (JSON or snappy protobuf), Prometheus remote write (snappy protobuf, decoded with `protowire`; dependency `github.com/golang/snappy`); keys also from Basic auth.
- Load test: `go run ./apps/server/cmd/loadtest` (`CONTRIBUTING.md`); 4 concurrent requests per project are admitted, so more workers on one project only measure 429s.
- Requests are stored with one COPY and answered after the commit; admission is bounded per project (in-flight cap, memory share, `PULSEWARD_OBSERVE_RATE_LIMIT` items/s) and globally (memory budget, DB writer slots).
- OTLP messages are charged before decoding (`decodeCost`, `jsonCost` in `otlp.go`: 640 bytes per record, span, point, event, ..., 128 per attribute or value, 512 per JSON object, where that exceeds the bytes' own charge); a body that would need more than one project's memory budget (128 MB, about 210000 empty records) answers 413. More than 100000 JSON objects (`_bulk`: action lines included) or Loki/remote write entries answer 413 too, never a silent cut.
- A failed database answers 503 with `Retry-After` (gRPC 14), which exporters retry (`storeFailed`); only data the database refuses (SQLSTATE classes 22, 23, 42, 54) answers 500.
- Usage (core/usage): `export()` checks `Usage.Admit` before admission (an OTLP status 429 whose message starts with `quota_exceeded:`, `Retry-After` or the gRPC pushback trailer; nothing read or stored) and records the uncompressed body bytes (Loki protobuf and remote write: the snappy block's decoded length) under the signal's unit after the commit
- Privacy at ingest (`redact.go`, the rules themselves in `internal/redact`, shared with Errors, in `export()` after decoding and before the rate limit, so every format and signal goes through it and redacted values never reach the tables): `PULSEWARD_OBSERVE_STORE_IP=false` (default true) drops the client IP attributes (`ipKeys`: `client.address`, `net.peer.ip`, `http.client_ip`, `X-Forwarded-For` headers, ...).
  - Per project `observe.redaction` (Project routes `GET/PUT /redaction`, `observe.settings.manage`, audited `observe.redaction.updated`; UI Observe > Privacy, `nav[].project`) holds up to 50 attribute keys to drop (exact or `*` globs, at any depth of attribute maps and structured bodies, also removed from the metric catalog's keys) and masks (`email`, `card` Luhn, `iban` mod 97, `token` Bearer/Basic/JWT/`*token=`/`password=`, `ip`) for log bodies, span status messages and string attribute values.
  - Compiled per project and cached 30 s (`redactTTL`: a change reaches other instances within that); a body that is a JSON object as text loses dropped keys too, also when it was cut at 32 KB (`jsonLine`); no rule = no walk; a failed rule load fails the request.
- Parameters with NUL or invalid UTF-8 answer 422 in `m.read` (404 in a path) and when a rule is saved (`badText`, `validText`): a write route or background query taking text needs the check itself.
- Metric points get a fixed allowlist of identity resource attributes copied into their attributes (`identityKeys` in `convert.go`: `host.name`, `container.name`, `k8s.*`, `service.instance.id`, and the Collector postgresql receiver's `postgresql.{database,schema,table,index}.name`; a point attribute wins), so instances can be listed and replicas are separate series; other resource attributes are not kept for metrics.
- The catalog row of a metric (`observe.metrics`, `storeMetrics`) is rewritten only for a new service, attribute key or definition, or once a minute for `last_seen` (which only orders the catalog), not on every export.

## Storage and queries

- Logs, spans, metric points and span rollups live in day-partitioned tables (`<table>_pYYYYMMDD`, UTC) that `Run` creates ahead and drops after `PULSEWARD_OBSERVE_RETENTION_DAYS` (later while an organization still has to archive the day, `archive.go`); ingest recreates a missing partition itself.
- Every dashboard read route is wrapped in `m.read` (`api.go`): a read-only transaction with `SET LOCAL statement_timeout` (`queryTimeout`, 15 s) that the handler's queries reach through `m.db(ctx)` (the pool outside a request, e.g. alert evaluation); a cancelled query answers 422 `query_timeout` ("narrow the time range or add filters"); ingest never goes through it, so new read handlers use `m.read` and `m.db(ctx)`, never `m.deps.Pool` directly. It also sets `plan_cache_mode = force_custom_plan`: generic plans misjudge `project_id = ANY(...)` with a time range.
- The dashboard API is org-wide (`OrgWide`, `/api/v1/orgs/{org}/observe/...`, rows carry `project`); a service is a name within a project, the metric catalog is merged by name across projects.
- The log list, export and field sample read the newest logs per project in index order (`newestLogsSQL`, LATERAL over `logs_time_idx`): with `project_id = ANY(...)` alone Postgres cannot use the index order and sorted every log of the range (1 s per million). Keep `ORDER BY ... LIMIT` queries over logs, spans or events on that pattern.
- `queryTraces` reads root spans per project in index order (LATERAL over `spans_root_idx`, n each, then merged) like the rootless candidate scan.
- RED rollups (`rollups.go`, migration 0013, `observe.span_rollups`): `storeSpans` copies per-minute aggregates (project, service, environment, span name and kind for server/consumer spans; one kind-0 row with name '' for all other spans of a service) with count, errors and a sparse log histogram of durations (bucket i = (2^((i-1)/8), 2^(i/8)] ns) in the same transaction as the spans, one set of rows per export
- `compactRollups` (every minute, advisory lock, minutes 2 h to 2 min back, delete + insert in one statement, so a crash rolls back; two-level aggregation, no join of CTEs: that join planned as a nested loop and took 45 s for 5000 keys) merges each key's rows.
- `red()` (`redOpts`) serves `/services`, `/services/{name}` and the service map's nodes: rollups for the whole minutes of the range, at its partial edge minutes the raw server/consumer spans (`spans_red_idx`; spans has no index over all kinds, so never count all raw spans of an edge) and the other spans from the edge minutes' kind-0 rollups (Spans may include up to a minute beyond each edge), only raw spans when the range starts before `observe.rollup_state.since` (migration time + 10 min) or a chart bucket is under a minute.
  - Every p95 there comes from the histogram (within ~9 %; requests and errors exact); more than 200000 result rows (groups x buckets x histogram buckets) answer 422 `query_too_large` instead of cut histograms; the service map's edges and span alert rules stay raw.
- The environment filter matches the resource attribute `deployment.environment[.name]`.
- Client fields get `clientinfo` at query time.

## Logs

- Log bodies take any AnyValue; a severity text without a number is mapped to its SeverityNumber; the severity filter is a minimum, and its lowest level (`trace`) also keeps logs without a severity (0).
- Log search `q` (`search.go`, also in log alert filters and saved views): words and `"phrases"` match the body (ILIKE, trigram index; free text never matches attribute values, which no index would serve), `a b`/`AND`, `OR` (binds looser), `( )` up to 5 deep, `-x`/`NOT x`, attribute conditions `key=value`, `key!=value` (differs or missing), `key>N`/`>=`/`<`/`<=` (numbers and numeric strings), `key:*` (exists), `key="a b"`.
  - A word is a condition only when it starts with a key and an operator (quote `"id=1"` to search text); max 1000 chars, 20 terms.
- `attr=` (logs and spans) takes one such condition.
- Equality is jsonb `@>` on `attributes` OR `resource` (string, plus number/boolean when the value reads as one), served by GIN `jsonb_path_ops` indexes on both log columns (migration 0011, on the partitioned parent: built on every existing partition at migration time, blocking, and created with each new one).

## Traces

- Traces whose root span never arrived are listed by their earliest server or consumer span, found among the newest `min(20*n, 20000)` server/consumer spans per project (`queryTraces`: an index-ordered scan on `spans_red_idx` with only project, range and cursor; the filters and the `orphanRoot` probe run on those rows).
  - When that cap is hit the page ends at the last candidate (`edge`) and `nextCursor` continues below it, so pages can be short or empty; traces with neither a root nor such a span stay unlisted.
- A trace may cross projects: the orphan probe, the trace filters and the figures look at its spans in every project of the request, so it is one row, listed by its root.
- Trace filters `spanName`/`spanKind` make one span match `service`, `status` and `attr` together; the Services and operation links use them with `spanKind=server,consumer`, and `spanFilter` (shared by span alert rules and `/spans/top`) accepts them too; the recommended rule and the request templates use `spanKind=server,consumer` (web `REQUEST_KINDS` in `lib.tsx`; `index.tsx` hard-codes it to stay out of the page chunks).
- `GET /traces/{id}` takes `status=error`, `service`, `spanName`, `limit` and returns `total`.

## Metrics

- Metrics: all five OTLP types (summaries keep count, sum and quantiles), exemplars per point (links to traces, same filters as the series; skipped for alerts, comparisons and dashboard cards).
  - rate/increase/count/percentiles use per-series deltas, converting cumulative points at query time (window `lag` over project, service, environment, attributes, temporality; reset = new start time or falling value).
  - The temporality is per point (`metric_points.cumulative`; NULL = a gauge or stored before migration 0015: the catalog's, which only knows the last sender's); `rate` divides a delta by the bucket's length or the time the delta covers, whichever is longer.
  - An interval in which an exponential histogram's bounds moved is left out of percentiles; more than 200000 result rows read only the groups with the most points (`query.only`), or answer 422 `query_too_large` (alert rules: an error).
  - Histogram percentiles read each series' own bucket bounds, and differing layouts of one metric (two SDKs, Traefik's Prometheus vs OTLP buckets) are merged onto the union of their bounds (`mergeBuckets`).
- `/metrics/query?compare=previous` adds `previous` (`comparePrevious`): the first 5 series over the preceding range of equal length, bucketed on the current buckets shifted back and returned on the current timestamps.
- Metric `attr` filters also take `key!=value`.
- `MetricInfo.aggs` lists a metric's aggregations (the 422 on `agg` names them)
- `/metrics` filters by `q=` and `service=`.

## Explore

- Saved views (`observe.saved_views`): org-shared URL query strings, `observe.views.manage`.
- Field list/facets: a sample of the newest 2000 matching records; spans: of the newest traces, found by their root, server and consumer spans, with the whole range as fallback.
- Live tail is dashboard polling every 2 s. The service map joins spans to parent spans of another service.
- Log context (`logtools.go`, `GET /logs/context?id=&at=&before=&after=`): the record by id + timestamp (also the permalink fetch, `?log=&at=` on the logs page) and up to 100 records of the same project, service and instance (`service.instance.id`, else `host.name` + `container.name`) on each side, only within an hour of it. Filters are ignored, a project out of scope 404s.
- Exports (`/logs/export`, `/traces/export`, `format=csv|json`): the list filters via `logFilter`/`traceFilter`, max 10000 newest first, CSV cells defused like the audit export.
- Counts by field (`/logs/top`, `/spans/top?field=`): an attribute key (`searchKeyRe`, max 200) or built-ins `service.name`, `severity` / `name`, `status`; top 10 exact counts + `other`, per histogram bucket. Span filters apply span by span. UI: `groupBy=` in the URL, `explore.tsx`.
- Saved views record the projects they covered and are listed only to users who see all of them.

## Alerts

- Rules (`alerts.go`) are per project, on log/span/metric queries (the list page's filters), evaluated every minute by `Run`. The window of log and span rules ends `alertLag` (30 s) ago: apps send in batches, and rows arriving after an evaluation would never count.
  - Claimed with SKIP LOCKED, `alertWorkers` = 4 at a time, each up to its own now. A rule edited or disabled since the claim writes and notifies nothing (`lockUnchanged`). Lock the rule row before its groups.
  - A failed evaluation sets `last_error` and state `error`, but a rule firing or without data keeps its state so that it still resolves.
- States firing/cooldown/resolved (`transition`) at two levels (migration 0012): `threshold` = warning (every rule before 0012 fired as a warning), plus optional `critical` beyond it in the operator's direction; at least one set, 422 on `threshold`/`critical`.
  - `level` = the level the value holds, `fired_level` = the highest notified since firing started. Warning -> critical sends `alert.escalated` at once with `SeverityCritical` despite the cooldown, critical -> warning is quiet, firing at critical is `SeverityCritical`.
- History (`observe.alert_history`): every transition (`firing`, `escalated`, `deescalated`, `no_data`, `resolved`) with level, value, threshold; kept 90 days, 500 per rule (`pruneAlertHistory`, hourly in `runAlerts`). `GET /alerts/{id}/history?cursor=` (OrgWide view, keyset `{entries, nextCursor}`; entries of `groupBy` rules carry `group`). UI: the rule row's History drawer, each entry linking to the list page over its window.
- Saving a rule with a changed condition (signal, filters, metric, agg, op, thresholds, window, groupBy, noData), disabling it or deleting it first resolves (history entry and `alert.resolved`, `resolveStates`/`notifyResolved`) the rule or groups that were firing or without data, then resets state and `observe.alert_groups`. Other edits (name, channels, cooldown) keep the state.
- `no_data` per rule for an aggregation without data: `ok` resolves, `alert` enters state `no_data` and sends `alert.no_data`, `keep` stays in its state; default `keep` for metrics and span `error_rate`/`p95`, `ok` for counts (`defaultNoData`).
- Sent with `Deps.Notify.Notify` to the rule's `channel_ids` (validated with `ValidChannels`): `Source: "observe"`, events `alert.firing`/`alert.escalated`/`alert.no_data`/`alert.resolved`/`test`, `DedupKey` per rule.
- `groupBy` (migration 0014; `service.name` or an attribute key, for metrics one of the metric's attributes, 422 otherwise) evaluates each group on its own (`evaluateGroups`: the stored groups not ok first, so a cut never resolves them, then the most rows/points, at most max(50, stored); `groups_over` counts the rest, logged once; `evaluateGrouped`: per-group state, level, cooldown and no-data in `observe.alert_groups`, which holds only groups not ok; one without data for a day resolves (`alert.resolved`, history entry) and is deleted; a group missing from an evaluation counts 0 for counts, no data otherwise; the rule's state/level/value summarize the groups), notifications name the group (title, field, `DedupKey` per rule and group (`observe.alert:<rule>:<group>`, over 200 chars with a SHA-256 hex of the group instead, `maxDedupKey`), `Data.group`, link narrowed by `service=`/`attr=`).
- `forMinutes` (migration 0016, 0-1440, 0 = at once): a rule or group not firing waits in state `ok` with `pending_since` until its condition has held that long at every evaluation (`transition`; tolerance one `alertTick`), either level counts, no-data alerts do not wait, missing data under `keep` neither fires nor ends the wait.
  - Waiting groups are `alert_groups` rows in state `pending`, which the API leaves out (the rule's `pendingSince` is the longest waiting group). Changing it keeps the state.

## Built-in dashboards

- Built-in dashboards (`dashboards.go`, templates `dashboards/<n>-<id>.json` embedded, listed in file name order; no query editor, no stored state): a template has `sources` (metric + attribute naming an instance; `service.name` = the service), `summary` figures (optional `warn`/`danger` thresholds, `invert` = 1 - value, `max` = candidates of the capacity behind the figure in bytes, e.g. `system.memory.limit` (enabled in the Connect page's and the prompt's Collector config) or a container's memory limit; 0 = no limit) and `panels`, each a list of candidate queries (OTel v0/v1 attribute names, Prometheus exporters) of which the first present in the catalog with every attribute key it needs wins (`resolve`)
- `GET /dashboards[?service=]` lists templates with the instances seen in the last hour of the range and their figures (`value` = newest 2-minute bucket, `trend` = the last hour, `max`; the cards show shares as bars in the threshold colour, "used of max", the rest with a sparkline), `GET /dashboards/{id}?key=&value=` returns the resolved panels (missing ones only with a hint), whose data the web fetches from `/metrics/query`.
- Templates: `host`, `containers` (docker_stats, cAdvisor), `postgresql` (receiver, postgres_exporter), `traefik` (its OTLP or Prometheus metrics, instance = service), `nodejs`, `http-server`, `mysql` (receiver, mysqld_exporter), `redis` (receiver, redis_exporter), `nginx` (receiver, nginx-prometheus-exporter); metric names and attributes were taken from real senders (Collector 0.166, Traefik 3.8, current exporters): verify against a real sender when adding one.
- Prometheus exporters scraped by the Collector carry their `instance` as `service.instance.id`, by remote write as `instance`, so such templates list both sources; instances with an empty name are skipped.
- The Collector's redis and nginx receivers name no instance and mysql's `service.instance.id` is a UUID, so the documented configs set `service.instance.id` with a `resource` processor. mysqld_exporter sends most counters as gauges (`bytes_sent`, `innodb_buffer_pool_reads`): no `rate` on those.
- `TestDashboardTemplates` validates every file.
