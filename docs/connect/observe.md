---
title: Observe with OpenTelemetry
label: Observe (OpenTelemetry)
description: Send logs, traces and metrics from the official OpenTelemetry SDKs or the Collector. Loki push, Elasticsearch bulk, Prometheus remote write and JSON logs work too.
order: 20
---

Pulseward speaks OTLP. Your app keeps the official OpenTelemetry SDKs (or an OpenTelemetry Collector); only the exporter points to Pulseward.

## Endpoints

| Protocol | Endpoint |
|---|---|
| OTLP/HTTP (protobuf or JSON, gzip optional) | `https://pulseward.example.com/ingest/observe` (the SDKs append `/v1/traces`, `/v1/metrics`, `/v1/logs`) |
| OTLP/gRPC | the server address itself, `https://pulseward.example.com` (needs [h2c from your proxy](../getting-started/public-install.md#option-2-your-own-proxy)) |

Auth: `Authorization: Bearer <observe ingest key>`. Create the key under **Connect > Observe** or **Project settings > API keys** (product Observe). It is a secret: server side only, never in a browser bundle. A request body may be at most 8 MB.

## Configure the SDK

Use the standard environment variables, so nothing is hard-coded:

```sh
# Pulseward Observe (OTLP)
OTEL_EXPORTER_OTLP_ENDPOINT=https://pulseward.example.com/ingest/observe
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20<observe ingest key>
OTEL_SERVICE_NAME=api
OTEL_RESOURCE_ATTRIBUTES=deployment.environment.name=production,service.version=<release>
```

- `service.name`: one per deployable (`web`, `api`, `worker`).
- `deployment.environment.name`: the Pulseward environment slug; the dashboard's environment filter matches it.
- `service.version`: the release or git SHA. Use the same value as the Sentry `release` if you also use [Errors](errors.md).

Then add the SDK for your language as described on opentelemetry.io (for example `@opentelemetry/sdk-node` with `@opentelemetry/auto-instrumentations-node`, `opentelemetry-distro` for Python, the Java agent). All metric types, span events, links and exemplars are kept; log attributes become searchable fields.

Runtime and HTTP metrics fill built-in cards under **Observe > Dashboards** by themselves (Node.js among them).

## Servers: the OpenTelemetry Collector

Host metrics (CPU, memory, disk, network), containers and self-hosted PostgreSQL, MySQL or MariaDB, Redis and nginx come from one Collector (contrib distribution) per host. They fill the **Hosts**, **Containers**, **PostgreSQL**, **MySQL**, **Redis** and **nginx** dashboards. Minimal host config:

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
          system.memory.limit: { enabled: true }
      filesystem:
        metrics:
          system.filesystem.utilization: { enabled: true } # off by default: disk usage in percent
        exclude_fs_types:
          fs_types: [autofs, binfmt_misc, cgroup2, devpts, devtmpfs, nsfs, overlay, proc, squashfs, sysfs, tmpfs, tracefs]
          match_type: strict
      disk:
      network:

processors:
  resource_detection:
    detectors: [env, system]

exporters:
  otlp_http/pulseward:
    endpoint: https://pulseward.example.com/ingest/observe
    headers:
      Authorization: Bearer ${env:PULSEWARD_OBSERVE_KEY}
    sending_queue:
      batch:
        max_size: 8192 # required: unbounded batches exceed the 8 MB request limit

service:
  pipelines:
    metrics:
      receivers: [host_metrics]
      processors: [resource_detection]
      exporters: [otlp_http/pulseward]
```

`root_path` is the host's root as the Collector sees it: in a container, mount it with `/:/hostfs:ro`; without one, remove the line.

To be alerted before a disk fills up, add a **Metric threshold** rule on `system.filesystem.utilization` with the aggregation `max` and, for example, `> 0.85`. The preset `avg` would hide one full disk among empty ones.

Older Collector releases call these components `hostmetrics`, `resourcedetection` and `otlphttp`; check with `otelcol-contrib components`. The Connect page has complete tabs for hosts, containers (`docker_stats`), PostgreSQL, MySQL, Redis, nginx, Traefik and a Compose service for the Collector.

MySQL, Redis and nginx each need a pipeline that sets `service.instance.id`, the server's name on its dashboard. Without it Redis and nginx do not appear, and MySQL appears under a UUID. For Redis, add to the config above:

```yaml
receivers:
  redis:
    endpoint: localhost:6379
    # password: ${env:REDIS_MONITOR_PASSWORD}
    collection_interval: 30s
    metrics:
      redis.maxmemory: { enabled: true } # the card shows "used of max"

processors:
  resource/redis:
    attributes:
      - { key: service.instance.id, value: "my-server:6379", action: upsert } # the instance name on the dashboard

service:
  pipelines:
    metrics/redis: # next to the metrics pipeline: the name must reach only this receiver
      receivers: [redis]
      processors: [resource_detection, resource/redis]
      exporters: [otlp_http/pulseward]
```

Traefik sends its metrics directly, no Collector needed:

```yaml
metrics:
  otlp:
    serviceName: traefik
    addServicesLabels: true
    http:
      endpoint: https://pulseward.example.com/ingest/observe/v1/metrics
      headers:
        Authorization: Bearer <observe ingest key>
```

## Log shippers and Prometheus

Same key everywhere. Where a tool only supports Basic auth, use any user name and the key as password.

| Path under `/ingest/observe` | Accepts |
|---|---|
| `/v1/json` | JSON array or NDJSON of log objects (Fluent Bit `http`, Vector `http`) |
| `/es/_bulk`, `/es/{index}/_bulk` | Elasticsearch bulk API (Filebeat, Logstash, Fluent Bit `es`, Vector `elasticsearch`) |
| `/loki/api/v1/push` | Loki push (Promtail, Grafana Alloy) |
| `/prometheus/api/v1/write` | Prometheus remote write 1.0 |

```yaml
# Promtail / Grafana Alloy: Loki push
clients:
  - url: https://pulseward.example.com/ingest/observe/loki/api/v1/push
    bearer_token: <observe ingest key>

# Prometheus: remote write
remote_write:
  - url: https://pulseward.example.com/ingest/observe/prometheus/api/v1/write
    authorization:
      credentials: <observe ingest key>
```

```yaml
# Filebeat / Logstash: Elasticsearch bulk API
output.elasticsearch:
  hosts: ["https://pulseward.example.com/ingest/observe/es"]
  username: "pulseward"
  password: "<observe ingest key>"
```

## Privacy

Keep secrets out of attributes and log fields. As a safety net, **Observe > Privacy** (per project) drops attribute keys and masks emails, card numbers, IBANs, tokens and IPs at ingest. An instance admin can drop client IP attributes for the whole instance (Account > Instance admin, Client IP addresses, or [`PULSEWARD_OBSERVE_STORE_IP=false`](../operations/configuration.md)).

## Alerts

Alert rules watch logs (for example a count of `severity=error`), spans (error rate, p95 latency) or metrics, per project. The window of log and span rules ends 30 seconds ago, so that records apps send in batches are in it. With **Alert per** (for example `service.name`, `http.route` or a metric attribute such as `host.name`) each value fires, notifies and resolves on its own, with its own cooldown; a rule evaluates at most 50 values (those already alerting first, then the busiest), and a value without data for a day resolves. Changing a rule's condition, disabling or deleting it resolves what was alerting first, so incidents in PagerDuty and other tools close; editing only its name, channels or cooldown keeps its state. With **For (minutes)** a rule fires only once its condition has held at every evaluation (one a minute) for that long, so short spikes stay quiet; the rule shows since when it holds. The "no data" alert does not wait.

See [Alerts and channels](alerts.md).

## Services and percentiles

The Services list, a service's page and the service map's nodes read per-minute rollups of server and consumer spans, written at ingest. Request and error counts are exact; the span count of the Services list may include spans of up to a minute beyond each end of the range. The p95 durations there are estimated from a histogram with about 9 % wide buckets, so they lie within about 9 % of the exact value. Ranges that start before the upgrade to rollups, and charts with buckets shorter than a minute, read the raw spans. Trace lists, span alert rules and the service map's edges always read the raw spans.
