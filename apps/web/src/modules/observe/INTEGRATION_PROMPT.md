# Integrate Pulseward observability (OpenTelemetry) into this app

You are working inside an application. Send its traces, metrics and logs to Pulseward Observe. Pulseward is an OTLP backend: the app uses the **official OpenTelemetry SDKs** (or an OpenTelemetry Collector), only the exporter points to Pulseward. Never write a custom telemetry client. Work in the steps below, in order, with small, reviewable changes in the code style of this repository.

What Pulseward needs to know:

- **OTLP/HTTP endpoint**: `{{ORIGIN}}/ingest/observe` (protobuf or JSON, gzip optional; the SDKs append `/v1/traces`, `/v1/metrics`, `/v1/logs`). **OTLP/gRPC**: the server address itself, `{{ORIGIN}}`.
- **Auth**: header `Authorization: Bearer <observe ingest key>`. The key is created in Pulseward (project settings → API keys, product Observe). It is a secret: server side only, never in a browser bundle or the repo.
- **Resource attributes**: `service.name` (one per deployable: `web`, `api`, `worker`), `service.version` (release or git SHA) and `deployment.environment.name` = the Pulseward environment slug (`production`, `staging`): the dashboard's environment filter matches it.
- All metric types, span events, links and exemplars are kept. Log bodies can be any value; attributes become searchable fields.

**Pulseward MCP**: if your client has the Pulseward MCP tools connected (`list_projects`, `create_api_key`, `api_request`, ...), you can do the Pulseward side yourself instead of sending the user to the dashboard. Find the organization and project with `list_organizations` and `list_projects` (ask if it is unclear which one is this app's), then **ask the user** whether you should create the Observe ingest key (`create_api_key`, product `observe`), and do it only after they agree. Say what you created (key names and prefixes, never full secrets). Without the tools, the user does these steps in Pulseward; tell them where.

## 1. Analyse the project (read only)

Write down (you need it for the report):

1. Languages, frameworks and every deployable process (web server, API, workers, cron jobs), how each starts, package manager, lint/typecheck/test/build commands.
2. Hosting (long-running server, Docker, serverless, Edge) and how env vars reach each process.
3. Existing OpenTelemetry (`@opentelemetry/*`, `@vercel/otel`, `instrumentation.ts`, `opentelemetry-instrument`, `otel` in Go), APM agents (Datadog, New Relic, Elastic) and Sentry SDKs 8+ (they start their own OpenTelemetry setup).
4. The logger (pino, winston, console, `logging`, `slog`, zap, logrus) and where logs go today (stdout, files, a log service).
5. Libraries worth instrumenting: HTTP server/client, database driver/ORM, Redis, queues, gRPC, GraphQL.
6. Existing metrics (Prometheus `/metrics`, StatsD, custom counters).

## 2. Configure the exporter

Use the standard environment variables, so nothing is hard-coded. Add them to `.env.example` with a comment, and to the env validation schema if the app has one. Without the endpoint the app must still start (exporting off or failing silently, never crashing):

```sh
# Pulseward Observe (OTLP). Key: Pulseward → project settings → API keys (Observe).
OTEL_EXPORTER_OTLP_ENDPOINT={{ORIGIN}}/ingest/observe
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20<observe ingest key>
OTEL_SERVICE_NAME=<service name>
OTEL_RESOURCE_ATTRIBUTES=deployment.environment.name=production,service.version=<release>
```

## 3. Instrument

- **Node.js**: `@opentelemetry/sdk-node` with the OTLP proto exporters for traces, metrics (`PeriodicExportingMetricReader`) and logs (`BatchLogRecordProcessor`), and `@opentelemetry/auto-instrumentations-node` (disable noisy ones such as `fs` and `dns`). Start it before anything else (`--import ./instrumentation.mjs` or the first import), and `await sdk.shutdown()` on SIGTERM so the last batch is sent.
- **Next.js**: `instrumentation.ts` `register()`, with `@vercel/otel` (`registerOTel({ serviceName })`) or the Node SDK above loaded only when `process.env.NEXT_RUNTIME === "nodejs"`.
- **Python**: `opentelemetry-distro` + `opentelemetry-exporter-otlp-proto-http`, `opentelemetry-bootstrap -a install`, start with `opentelemetry-instrument`; logs with `OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED=true` and `OTEL_LOGS_EXPORTER=otlp`.
- **Go**: `otlptracehttp`, `otlpmetrichttp`, `otlploghttp` with the SDK providers, `otelhttp` for servers and clients, the driver's instrumentation (`otelpgx`, `otelsql`), `otelslog` (or the logger's bridge) for logs; shut the providers down on exit.
- **Other languages**: the official OpenTelemetry SDK and auto-instrumentation for the platform, same env vars.
- **Logs**: bridge the existing logger to the OpenTelemetry Logs SDK (`@opentelemetry/instrumentation-pino`, `@opentelemetry/winston-transport`, the Python logging handler, `otelslog`) so records carry the trace and span IDs. Keep the existing log output. If logs cannot go through the SDK (stdout-only platforms), Pulseward also accepts JSON/NDJSON (`/ingest/observe/v1/json`), Loki push and the Elasticsearch bulk API from Fluent Bit, Vector or Promtail with the same key; describe that option in the report instead of building it.
- **Metrics**: the runtime and HTTP metrics of the instrumentations; Pulseward builds dashboards from them by itself (Observe → Dashboards), so prefer the standard ones: on Node.js add `@opentelemetry/instrumentation-runtime-node` (event loop, heap, GC; Node.js 22.15+) and, for process memory and CPU, `@opentelemetry/host-metrics`; HTTP server instrumentations record `http.server.request.duration`. Add custom metrics only for a few clear business signals (sign-ups, jobs processed, queue depth), ask first. An existing Prometheus endpoint can stay; Prometheus remote write to `{{ORIGIN}}/ingest/observe/prometheus/api/v1/write` is an option for the report.
- **Servers**: if the repository deploys to its own servers or VMs (Docker Compose, Ansible, Terraform), mention in the report that host metrics (CPU, memory, disk, network) need one OpenTelemetry Collector per host with the `host_metrics` receiver (plus `docker_stats` for Docker containers and `postgresql` for a self-hosted PostgreSQL, with a `pg_monitor` user), or node_exporter with Prometheus remote write, and that Traefik can send its metrics directly (`metrics.otlp`); each fills its dashboard by itself, and Pulseward → Observe → Connect has the configuration. Do not set this up unless the user asks.
- **Spans**: add manual spans only around important work the instrumentations cannot see (background jobs, external calls without instrumentation), with low-cardinality names.
- **Sentry**: if a Sentry SDK 8+ runs in the same process, only one tracer provider may be registered: set `skipOpenTelemetrySetup: true` in `Sentry.init` and follow Sentry's "Using your existing OpenTelemetry setup" guide for the installed version.
- **Never record secrets**: no auth headers, cookies, tokens, passwords or full request bodies as attributes or log fields; check the HTTP instrumentation's header capture settings. Personal data (emails, IPs) only if the user agrees. As a safety net, Observe > Privacy (per project) can drop attribute keys and mask emails, card numbers, IBANs, tokens and IPs at ingest; point the user to it, it does not replace keeping secrets out of the telemetry.
- **Volume**: sample traces only if traffic is high (`OTEL_TRACES_SAMPLER=parentbased_traceidratio`, `OTEL_TRACES_SAMPLER_ARG=0.2`); keep everything by default. Browser telemetry is out of scope unless the user asks: it would need a separate public setup.
- **Serverless**: flush before the function freezes (`forceFlush()` at the end of the handler, or the platform integration such as `@vercel/otel`).

## 4. Verify

- Run the app's lint, typecheck, tests and build; all must pass without the OTEL env vars set. Tests must not export anything.
- Tell the user how to check it: start the app with the env vars set and make a few requests; traces appear in Pulseward → Observe → Traces under the `service.name`, logs under Logs (linked to their traces), metrics under Metrics and, for runtime and HTTP metrics, as cards under Dashboards, within seconds.

## 5. Report

Finish with:

1. Files changed or added, packages and versions installed.
2. Each process: service name, how telemetry starts and stops, signals exported.
3. Instrumentations enabled and disabled, manual spans and custom metrics added.
4. How logs reach Pulseward and whether they carry trace IDs.
5. Env vars added and where to set them.
6. Open questions and risks (Sentry/APM conflicts, serverless flushing, sampling, data that might be sensitive).
