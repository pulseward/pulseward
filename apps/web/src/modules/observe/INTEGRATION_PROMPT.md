# Integrate Pulseward observability (OpenTelemetry) into this app

You are working inside an application. Send its traces, metrics and logs to Pulseward Observe. Pulseward is an OTLP backend: the app uses the **official OpenTelemetry SDKs** (or an OpenTelemetry Collector), only the exporter points to Pulseward. Never write a custom telemetry client. Work in the steps below, in order, with small, reviewable changes in the code style of this repository.

What Pulseward needs to know:

- **OTLP/HTTP endpoint**: `{{ORIGIN}}/ingest/observe` (protobuf or JSON, gzip optional; the SDKs append `/v1/traces`, `/v1/metrics`, `/v1/logs`). **OTLP/gRPC**: the server address itself, `{{ORIGIN}}`.
- **Auth**: header `Authorization: Bearer <observe ingest key>`. The key is created in Pulseward (project settings → API keys, product Observe). It is a secret: server side only, never in a browser bundle or the repo.
- **Resource attributes**: `service.name` (one per deployable: `web`, `api`, `worker`), `service.version` (release or git SHA) and `deployment.environment.name` = the Pulseward environment slug (`production`, `staging`): the dashboard's environment filter matches it.
- All metric types, span events, links and exemplars are kept. Log bodies can be any value; attributes become searchable fields.

**Pulseward MCP**: if your client has the Pulseward MCP tools connected (`list_projects`, `create_api_key`, `api_request`, ...), you can do the Pulseward side yourself instead of sending the user to the dashboard. Find the organization and project with `list_organizations` and `list_projects` (ask if it is unclear which one is this app's), then **ask the user** whether you should create the Observe ingest key (`create_api_key`, product `observe`) and alert rules (a good start per service: spans `error_rate` above 5 % over 5 minutes, spans `p95` above the latency the user names, logs with `severity=error` above a count; channels from GET `/orgs/{org}/notify/channels`, `get_api_reference` has the body), and do each only after they agree. Say what you created (key names and prefixes, never full secrets). If the tools are not connected, offer once to connect them: the user creates a personal API token in {{ORIGIN}}/account/tokens (restricted to this organization, with an expiry, access preset "App setup", or at least the scopes `*.*.view`, `tenancy.keys.manage`, `observe.alerts.manage`; they must hold these permissions themselves) and adds the MCP server with the snippet shown there in their own terminal or client config, never by pasting the token into this chat, then restarts the client. If a tool answers 404, the user or the token lacks a permission or scope: say which one instead of working around it. If they decline, they do these steps in Pulseward; tell them where.

## 1. Analyse the project (read only)

Write down (you need it for the report):

1. Languages, frameworks and every deployable process (web server, API, workers, cron jobs), how each starts, package manager, lint/typecheck/test/build commands.
2. Hosting (long-running server, Docker, serverless, Edge) and how env vars reach each process.
3. Existing OpenTelemetry (`@opentelemetry/*`, `@vercel/otel`, `instrumentation.ts`, `opentelemetry-instrument`, `otel` in Go), APM agents (Datadog, New Relic, Elastic) and Sentry SDKs 8+ (they start their own OpenTelemetry setup).
4. The logger (pino, winston, console, `logging`, `slog`, zap, logrus) and where logs go today (stdout, files, a log service).
5. Libraries worth instrumenting: HTTP server/client, database driver/ORM, Redis, queues, gRPC, GraphQL.
6. Existing metrics (Prometheus `/metrics`, StatsD, custom counters).
7. Own servers: does the repository deploy to servers or VMs it manages (Docker Compose files for a host, Ansible, Terraform, systemd units, Kubernetes manifests or Helm charts) rather than only to a platform (Vercel, Railway, Render, Fly)? Note each host role, its containers, self-hosted databases (PostgreSQL) and reverse proxies (Traefik, nginx, Caddy). Step 4 needs this.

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

The setups below name the official packages; take their current API and configuration from the docs, not from memory: opentelemetry.io/docs/languages/<language>/ (incl. zero-code instrumentation), the OpenTelemetry Registry (opentelemetry.io/ecosystem/registry) for library instrumentations, and for the Collector the component READMEs in opentelemetry-collector-contrib of the release you pin. Without web access, read the installed packages' README, types and CHANGELOG. Install current stable versions. If the docs and this guide disagree on an SDK API, follow the docs; on Pulseward facts (endpoint, header, attributes it reads, request size limit), follow this guide, and name the difference in the report.

- **Node.js**: `@opentelemetry/sdk-node` with the OTLP proto exporters for traces, metrics (`PeriodicExportingMetricReader`) and logs (`BatchLogRecordProcessor`), and `@opentelemetry/auto-instrumentations-node` (disable noisy ones such as `fs` and `dns`). Start it before anything else (`--import ./instrumentation.mjs` or the first import), and `await sdk.shutdown()` on SIGTERM so the last batch is sent.
- **Next.js**: `instrumentation.ts` `register()` loading the Node SDK above only when `process.env.NEXT_RUNTIME === "nodejs"`. Keep `@vercel/otel` (`registerOTel({ serviceName })`) only if the app already uses it; it is Vercel's wrapper around the same SDK and reads the same env vars.
- **Python**: `opentelemetry-distro` + `opentelemetry-exporter-otlp-proto-http`, `opentelemetry-bootstrap -a install`, start with `opentelemetry-instrument`; logs with `OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED=true` and `OTEL_LOGS_EXPORTER=otlp`.
- **Go**: `otlptracehttp`, `otlpmetrichttp`, `otlploghttp` with the SDK providers, `otelhttp` for servers and clients, `otelslog` (or the logger's bridge) for logs; shut the providers down on exit. For the database driver take the instrumentation listed in the OpenTelemetry registry (opentelemetry.io/ecosystem/registry, e.g. `otelpgx`, `otelsql`).
- **PHP**: the `opentelemetry` PECL extension plus `open-telemetry/sdk`, `open-telemetry/exporter-otlp` and the framework's auto-instrumentation package (`open-telemetry/opentelemetry-auto-laravel`, `-symfony`, ...), configured with `OTEL_PHP_AUTOLOAD_ENABLED=true` and the env vars above; logs through the Monolog handler `open-telemetry/opentelemetry-logger-monolog`.
- **Java**: the OpenTelemetry Java agent (`-javaagent:opentelemetry-javaagent.jar`, or the Spring Boot starter), same env vars; it covers traces, metrics and the common loggers.
- **.NET**: `OpenTelemetry.Extensions.Hosting` with `OpenTelemetry.Exporter.OpenTelemetryProtocol` and the ASP.NET Core, HttpClient and runtime instrumentations, same env vars; logs with `builder.Logging.AddOpenTelemetry(...)`.
- **Other languages**: the official OpenTelemetry SDK and auto-instrumentation for the platform, same env vars.
- **Logs**: bridge the existing logger to the OpenTelemetry Logs SDK (`@opentelemetry/instrumentation-pino`, `@opentelemetry/winston-transport`, the Python logging handler, `otelslog`) so records carry the trace and span IDs. Keep the existing log output. If logs cannot go through the SDK (stdout-only platforms), Pulseward also accepts JSON/NDJSON (`/ingest/observe/v1/json`), Loki push and the Elasticsearch bulk API from Fluent Bit, Vector or Promtail with the same key; describe that option in the report instead of building it.
- **Metrics**: the runtime and HTTP metrics of the instrumentations; Pulseward builds dashboards from them by itself (Observe → Dashboards), so prefer the standard ones: on Node.js add `@opentelemetry/instrumentation-runtime-node` (event loop, heap, GC; Node.js 22.15+) and, for process memory and CPU, `@opentelemetry/host-metrics`; HTTP server instrumentations record `http.server.request.duration`. Add custom metrics only for a few clear business signals (sign-ups, jobs processed, queue depth), ask first. An existing Prometheus endpoint can stay; Prometheus remote write to `{{ORIGIN}}/ingest/observe/prometheus/api/v1/write` is an option for the report.
- **Spans**: add manual spans only around important work the instrumentations cannot see (background jobs, external calls without instrumentation), with low-cardinality names.
- **Sentry**: if a Sentry JavaScript SDK 8+ runs in the same process, only one tracer provider may be registered: follow the section "Use Sentry for Error Monitoring Only" of Sentry's OpenTelemetry custom setup guide for the installed version (initialize this OpenTelemetry setup before `Sentry.init`, no Sentry span processor, sampler or exporter, `tracesSampleRate` unset). Sentry's sampling settings never control what goes to Pulseward; the OpenTelemetry sampler does. Error events then carry the trace ID and link to their trace.
- **Never record secrets**: no auth headers, cookies, tokens, passwords or full request bodies as attributes or log fields; check the HTTP instrumentation's header capture settings. Personal data (emails, IPs) only if the user agrees. As a safety net, Observe > Privacy (per project) can drop attribute keys and mask emails, card numbers, IBANs, tokens and IPs at ingest; point the user to it, it does not replace keeping secrets out of the telemetry.
- **Volume**: sample traces only if traffic is high (`OTEL_TRACES_SAMPLER=parentbased_traceidratio`, `OTEL_TRACES_SAMPLER_ARG=0.2`); keep everything by default. Browser telemetry is out of scope unless the user asks: it would need a separate public setup.
- **Serverless**: flush before the function freezes (`forceFlush()` at the end of the handler, or the platform integration such as `@vercel/otel`).

## 4. Servers and infrastructure

Only if step 1.7 found servers the repository manages. Platforms (Vercel, Railway, Render, Fly) give no host access: skip this step and say so in the report. Propose what you would add and **ask the user** before changing any deployment files.

Host metrics (CPU, memory, disk, network), containers and self-hosted PostgreSQL, MySQL/MariaDB, Redis and nginx come from one **OpenTelemetry Collector (contrib distribution) per host**. Pulseward builds the dashboards from them by itself (Observe → Dashboards: Hosts, Containers, PostgreSQL, MySQL, Redis, nginx, Traefik). Use the current component names below (`host_metrics`, `resource_detection`, `otlp_http`); older Collectors call them `hostmetrics`, `resourcedetection`, `otlphttp`. Pin the image to a current release and check that names exist in it (`otelcol-contrib components`) instead of names from memory.

`otelcol-config.yaml` on the host:

```yaml
receivers:
  host_metrics:
    root_path: /hostfs
    collection_interval: 30s
    scrapers:
      cpu:
        metrics:
          system.cpu.utilization: { enabled: true }
      load:
      memory:
        metrics:
          system.memory.utilization: { enabled: true }
          system.memory.limit: { enabled: true } # total memory: the card shows "used of total"
      filesystem:
        metrics:
          system.filesystem.utilization: { enabled: true }
        exclude_fs_types:
          fs_types: [autofs, binfmt_misc, cgroup2, devpts, devtmpfs, nsfs, overlay, proc, squashfs, sysfs, tmpfs, tracefs]
          match_type: strict
      disk:
      network:
  # Docker hosts (Containers dashboard); mount the socket (compose below):
  # docker_stats:
  #   endpoint: unix:///var/run/docker.sock
  #   collection_interval: 30s
  # Self-hosted PostgreSQL (PostgreSQL dashboard); in Postgres:
  #   CREATE ROLE otel_monitor LOGIN PASSWORD '...' IN ROLE pg_monitor;
  # postgresql:
  #   endpoint: localhost:5432
  #   username: otel_monitor
  #   password: ${env:POSTGRES_MONITOR_PASSWORD}
  #   databases: [app] # name them: without a list every database and table is collected
  #   collection_interval: 30s
  #   tls:
  #     insecure: true # plain connection; for TLS set insecure: false and ca_file

processors:
  resource_detection:
    detectors: [env, system] # host.name from OTEL_RESOURCE_ATTRIBUTES, else the OS

exporters:
  otlp_http/pulseward:
    endpoint: {{ORIGIN}}/ingest/observe
    headers:
      Authorization: Bearer ${env:PULSEWARD_OBSERVE_KEY}
    sending_queue:
      batch:
        max_size: 8192 # required: unbounded batches exceed Pulseward's 8 MB request limit and are dropped (413)

service:
  pipelines:
    metrics:
      receivers: [host_metrics] # add docker_stats, postgresql when enabled
      processors: [resource_detection]
      exporters: [otlp_http/pulseward]
```

The Collector as a Compose service on the host (or the equivalent Ansible role or systemd unit the repository uses):

```yaml
services:
  otelcol:
    image: otel/opentelemetry-collector-contrib:<current release>
    restart: unless-stopped
    network_mode: host # the host's network counters
    # user: "0:0" # only with docker_stats: the Docker socket is readable by root only
    volumes:
      - ./otelcol-config.yaml:/etc/otelcol-contrib/config.yaml:ro
      - /:/hostfs:ro
      # - /var/run/docker.sock:/var/run/docker.sock:ro # docker_stats
    environment:
      PULSEWARD_OBSERVE_KEY: ${PULSEWARD_OBSERVE_KEY} # from the host's untracked .env or secret store
      OTEL_RESOURCE_ATTRIBUTES: host.name=<server name>,service.name=host-metrics
      # POSTGRES_MONITOR_PASSWORD: ${POSTGRES_MONITOR_PASSWORD}
      # MYSQL_MONITOR_PASSWORD: ${MYSQL_MONITOR_PASSWORD}
```

- **MySQL or MariaDB, Redis, nginx**: each gets its receiver and a pipeline of its own that sets `service.instance.id`, the instance name on the dashboard. Without it Redis and nginx do not appear (their receivers name no instance) and MySQL appears under a UUID. For a second server of a kind repeat all three parts with a suffix (`redis/cache`). MySQL:
  ```yaml
  receivers:
    mysql:
      endpoint: localhost:3306
      username: otel_monitor
      password: ${env:MYSQL_MONITOR_PASSWORD}
      collection_interval: 30s
      tls:
        insecure: true # plain connection; for TLS set insecure: false and ca_file
      metrics:
        mysql.query.count: { enabled: true }
        mysql.query.slow.count: { enabled: true }

  processors:
    resource/mysql:
      attributes:
        - { key: service.instance.id, value: "my-server:3306", action: upsert } # the instance name on the dashboard

  service:
    pipelines:
      metrics/mysql: # next to the metrics pipeline: the name must reach only this receiver
        receivers: [mysql]
        processors: [resource_detection, resource/mysql]
        exporters: [otlp_http/pulseward]
  ```
  - MySQL user: `CREATE USER 'otel_monitor'@'%' IDENTIFIED BY '...'`, then `GRANT PROCESS, REPLICATION CLIENT ON *.*` and `GRANT SELECT ON performance_schema.*` to it.
  - Redis, the same way: `redis: { endpoint: localhost:6379, collection_interval: 30s, metrics: { redis.maxmemory: { enabled: true } } }`, plus `password` from an environment variable if it needs one.
  - nginx, the same way: `nginx: { endpoint: http://localhost:8081/status, collection_interval: 30s }`, with `server { listen 127.0.0.1:8081; location = /status { stub_status; } }` in nginx's configuration.
- **Traefik** sends its metrics directly, no Collector needed (static configuration; the dashboard's instance is `serviceName`):
  ```yaml
  metrics:
    otlp:
      serviceName: traefik
      addServicesLabels: true
      http:
        endpoint: {{ORIGIN}}/ingest/observe/v1/metrics
        headers:
          Authorization: Bearer <observe ingest key>
  ```
- **Existing Prometheus exporters** (node_exporter, postgres_exporter, mysqld_exporter, redis_exporter, nginx-prometheus-exporter, cAdvisor) can stay: scrape them with the Collector's `prometheus` receiver, or send Prometheus remote write to `{{ORIGIN}}/ingest/observe/prometheus/api/v1/write` with the same key.
- **Apps on the same host** may export to the local Collector instead of to Pulseward directly: add an `otlp` receiver (`protocols: { grpc:, http: }`) and `traces`, `metrics` and `logs` pipelines with the same exporter, and point the apps' `OTEL_EXPORTER_OTLP_ENDPOINT` at it (`http://localhost:4318`, no key in the apps). Offer it; do not switch apps over unasked.
- **Container logs** of apps that only write to stdout: the Collector's file log receiver on `/var/lib/docker/containers/*/*-json.log` with the `container` operator (mount that directory read-only), in a `logs` pipeline with the same exporter. Its name depends on the Collector version (`filelog`, or `file_log` where components were renamed): check with `otelcol-contrib components`.
- **Kubernetes**: there is no ready-made configuration in Pulseward. Use the official `opentelemetry-collector` Helm chart (DaemonSet with the `hostMetrics`, `kubernetesAttributes` and `logsCollection` presets) with the same exporter, its `sending_queue.batch` limit included, and say in the report that only the host dashboard is built in.
- The Observe key on a host is a secret: in an untracked `.env` next to the compose file or the deployment's secret store, never in the repository. One key per Pulseward project is enough for all its hosts.

## 5. Verify

- Run the app's lint, typecheck, tests and build; all must pass without the OTEL env vars set. Tests must not export anything.
- **Review before reporting** (never skipped): review your whole diff as a separate pass, through a reviewer subagent without your context if your client has one, else yourself as a reviewer would, against this guide, and fix everything it finds before the report, which lists what was found and fixed. Check: only official OpenTelemetry packages and the Collector (no custom client or exporter), one tracer provider per process, `service.name` and `deployment.environment.name` set for every process, `sending_queue.batch.max_size` on the exporter in every Collector config, no secrets or real keys in committed files, `.env.example` complete and commented, the app starts and its tests pass without the new env vars, nothing sent that this guide forbids (secrets, bodies, personal data the user did not agree to), every step done or named in the report as skipped with a reason.
- Tell the user how to check it: start the app with the env vars set and make a few requests; traces appear in Pulseward → Observe → Traces under the `service.name`, logs under Logs (linked to their traces), metrics under Metrics and, for runtime and HTTP metrics, as cards under Dashboards, within seconds. A host's Collector shows up as a card under Dashboards → Hosts (and Containers, PostgreSQL) within a minute.

## 6. Report

Finish with a report. Everything the user still has to do, or has to look up, is in it, nothing only in a file you wrote or an earlier message:

1. Files changed or added, and files written outside the diff by path (an untracked env file with real values), packages and versions installed.
2. Each process: service name, how telemetry starts and stops, signals exported.
3. Instrumentations enabled and disabled, manual spans and custom metrics added.
4. How logs reach Pulseward and whether they carry trace IDs.
5. Env vars added and where to set them, and where each value is (the file you wrote it to, the Pulseward page, or the key still to create).
6. Servers and infrastructure: the hosts found, what the Collector collects on each (or why step 4 was skipped), and what the user still deploys.
7. Open questions and risks (Sentry/APM conflicts, serverless flushing, sampling, data that might be sensitive).
8. Last, as the final lines: **Finish in Pulseward**: open {{ORIGIN}}/<org>/connect?project=<slug> → "Finish setup" (what is still open, and the recommended alert rules with one click); or, with the Pulseward MCP tools connected (see above), say "finish the Pulseward setup" and you create the alert rules.
