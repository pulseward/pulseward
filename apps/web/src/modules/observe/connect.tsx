// SPDX-License-Identifier: AGPL-3.0-only

import { useState } from "react";
import { Code, KeyRound, Plug, Server } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Tabs, TabPanel } from "@a31labs/rax/tabs";
import { AiPromptPanel } from "@/kernel/ai-prompt";
import { ConnectStatus } from "@/kernel/setup-guide";
import { ConnectKey, useConnectKey } from "@/kernel/connect-key";
import { observe } from ".";
import prompt from "./INTEGRATION_PROMPT.md?raw";

const KEY = "<your observe key>";

/** The integration prompt with this server's URL filled in. */
export const integrationPrompt = (origin: string) => prompt.replaceAll("{{ORIGIN}}", origin);

/** Setup snippets for the official SDKs and the Collector, all OTLP/HTTP. */
export function snippets(endpoint: string, key = KEY) {
  return {
    env: `OTEL_EXPORTER_OTLP_ENDPOINT=${endpoint}
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf
OTEL_EXPORTER_OTLP_HEADERS=Authorization=Bearer%20${key}
OTEL_SERVICE_NAME=my-service
OTEL_RESOURCE_ATTRIBUTES=deployment.environment.name=production`,
    node: `// npm i @opentelemetry/sdk-node @opentelemetry/exporter-trace-otlp-proto \\
//   @opentelemetry/exporter-metrics-otlp-proto @opentelemetry/exporter-logs-otlp-proto \\
//   @opentelemetry/sdk-metrics @opentelemetry/sdk-logs @opentelemetry/auto-instrumentations-node
// Endpoint and header come from the OTEL_EXPORTER_OTLP_* variables above.
import { NodeSDK } from "@opentelemetry/sdk-node";
import { OTLPTraceExporter } from "@opentelemetry/exporter-trace-otlp-proto";
import { OTLPMetricExporter } from "@opentelemetry/exporter-metrics-otlp-proto";
import { OTLPLogExporter } from "@opentelemetry/exporter-logs-otlp-proto";
import { PeriodicExportingMetricReader } from "@opentelemetry/sdk-metrics";
import { BatchLogRecordProcessor } from "@opentelemetry/sdk-logs";
import { getNodeAutoInstrumentations } from "@opentelemetry/auto-instrumentations-node";

const sdk = new NodeSDK({
  traceExporter: new OTLPTraceExporter(),
  metricReaders: [new PeriodicExportingMetricReader({ exporter: new OTLPMetricExporter() })],
  logRecordProcessors: [new BatchLogRecordProcessor({ exporter: new OTLPLogExporter() })],
  instrumentations: [getNodeAutoInstrumentations()],
});
sdk.start();`,
    python: `# pip install opentelemetry-distro opentelemetry-exporter-otlp-proto-http
# opentelemetry-bootstrap -a install   (instrumentation for your installed libraries)
# With the OTEL_EXPORTER_OTLP_* variables above set:
export OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED=true
export OTEL_LOGS_EXPORTER=otlp
opentelemetry-instrument python app.py`,
    go: `// go get go.opentelemetry.io/otel/sdk go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp
// Endpoint and header come from the OTEL_EXPORTER_OTLP_* variables above.
import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func setupTracing(ctx context.Context) (func(context.Context) error, error) {
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp))
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}
// Metrics and logs: otlpmetrichttp and otlploghttp work the same way.`,
    collector: `# OpenTelemetry Collector: forward everything to Pulseward
# Component names of current Collectors; older ones call otlp_http otlphttp
receivers:
  otlp:
    protocols:
      grpc:
      http:

exporters:
  otlp_http/pulseward:
    endpoint: ${endpoint}
    headers:
      Authorization: Bearer \${env:PULSEWARD_OBSERVE_KEY}
    sending_queue:
      batch:
        max_size: 8192 # caps a request below Pulseward's 8 MB limit

service:
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [otlp_http/pulseward]
    metrics:
      receivers: [otlp]
      exporters: [otlp_http/pulseward]
    logs:
      receivers: [otlp]
      exporters: [otlp_http/pulseward]`,
    host: `# otelcol-config.yaml: host metrics for Observe > Dashboards > Hosts (OpenTelemetry Collector contrib)
# Component names of current Collectors; older ones call them otlphttp, hostmetrics, resourcedetection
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

processors:
  resource_detection:
    detectors: [env, system] # host.name from OTEL_RESOURCE_ATTRIBUTES, else the OS

exporters:
  otlp_http/pulseward:
    endpoint: ${endpoint}
    headers:
      Authorization: Bearer \${env:PULSEWARD_OBSERVE_KEY}
    sending_queue:
      batch:
        max_size: 8192 # caps a request below Pulseward's 8 MB limit

service:
  pipelines:
    metrics:
      receivers: [host_metrics]
      processors: [resource_detection]
      exporters: [otlp_http/pulseward]`,
    compose: `# compose.yaml on the host, next to otelcol-config.yaml
services:
  otelcol:
    image: otel/opentelemetry-collector-contrib:latest # pin the current release
    restart: unless-stopped
    network_mode: host # the host's network counters
    # user: "0:0" # Containers tab: the Docker socket is readable by root only
    volumes:
      - ./otelcol-config.yaml:/etc/otelcol-contrib/config.yaml:ro
      - /:/hostfs:ro
      # - /var/run/docker.sock:/var/run/docker.sock:ro # Containers tab
    environment:
      PULSEWARD_OBSERVE_KEY: ${key}
      OTEL_RESOURCE_ATTRIBUTES: host.name=my-server,service.name=host-metrics
      # POSTGRES_MONITOR_PASSWORD: ... # PostgreSQL tab
      # MYSQL_MONITOR_PASSWORD: ... # MySQL tab`,
    docker: `# Add to otelcol-config.yaml: Observe > Dashboards > Containers
receivers:
  docker_stats:
    endpoint: unix:///var/run/docker.sock # mount it into the Collector (Docker Compose tab)
    collection_interval: 30s

service:
  pipelines:
    metrics:
      receivers: [host_metrics, docker_stats]

# cAdvisor instead: scrape it with the Collector's prometheus receiver, or remote write (Shippers tab).`,
    postgres: `# Add to otelcol-config.yaml: Observe > Dashboards > PostgreSQL
# In Postgres: CREATE ROLE otel_monitor LOGIN PASSWORD '...' IN ROLE pg_monitor;
receivers:
  postgresql:
    endpoint: localhost:5432
    username: otel_monitor
    password: \${env:POSTGRES_MONITOR_PASSWORD}
    databases: [app] # name them: without a list every database and table is collected
    collection_interval: 30s
    tls:
      insecure: true # plain connection; for TLS set insecure: false and ca_file

service:
  pipelines:
    metrics:
      receivers: [host_metrics, postgresql]

# postgres_exporter instead: scrape it with the Collector's prometheus receiver, or remote write.`,
    mysql: `# Add to otelcol-config.yaml: Observe > Dashboards > MySQL
# In MySQL or MariaDB: CREATE USER 'otel_monitor'@'%' IDENTIFIED BY '...';
#   GRANT PROCESS, REPLICATION CLIENT ON *.* TO 'otel_monitor'@'%';
#   GRANT SELECT ON performance_schema.* TO 'otel_monitor'@'%';
receivers:
  mysql:
    endpoint: localhost:3306
    username: otel_monitor
    password: \${env:MYSQL_MONITOR_PASSWORD}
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

# mysqld_exporter instead: scrape it with the Collector's prometheus receiver, or remote write.`,
    redis: `# Add to otelcol-config.yaml: Observe > Dashboards > Redis
receivers:
  redis:
    endpoint: localhost:6379
    # password: \${env:REDIS_MONITOR_PASSWORD}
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

# redis_exporter instead: scrape it with the Collector's prometheus receiver, or remote write.`,
    nginx: `# Add to otelcol-config.yaml: Observe > Dashboards > nginx
# In nginx: server { listen 127.0.0.1:8081; location = /status { stub_status; } }
receivers:
  nginx:
    endpoint: http://localhost:8081/status
    collection_interval: 30s

processors:
  resource/nginx:
    attributes:
      - { key: service.instance.id, value: "my-server:80", action: upsert } # the instance name on the dashboard

service:
  pipelines:
    metrics/nginx: # next to the metrics pipeline: the name must reach only this receiver
      receivers: [nginx]
      processors: [resource_detection, resource/nginx]
      exporters: [otlp_http/pulseward]

# nginx-prometheus-exporter instead: scrape it with the Collector's prometheus receiver, or remote write.`,
    traefik: `# traefik.yml (static configuration): metrics straight to Pulseward, no Collector needed
metrics:
  otlp:
    serviceName: traefik # the instance name on the dashboard
    addServicesLabels: true # per-service panels
    http:
      endpoint: ${endpoint}/v1/metrics
      headers:
        Authorization: Bearer ${key}

# Prometheus metrics (metrics.prometheus) scraped by the Collector work too.`,
    shippers: `# Log shippers and Prometheus (same key; Basic auth: any user name, the key as password)

# Fluent Bit: JSON over HTTP
[OUTPUT]
    Name    http
    Match   *
    Host    <your host>
    Port    443
    tls     On
    URI     /ingest/observe/v1/json
    Format  json
    Header  Authorization Bearer ${key}

# Vector
[sinks.pulseward]
type = "http"
inputs = ["app_logs"]
uri = "${endpoint}/v1/json"
encoding.codec = "json"
auth.strategy = "bearer"
auth.token = "${key}"

# Filebeat / Logstash / Fluent Bit "es": Elasticsearch bulk API
output.elasticsearch:
  hosts: ["${endpoint}/es"]
  username: "pulseward"
  password: "${key}"

# Promtail / Grafana Alloy: Loki push
clients:
  - url: ${endpoint}/loki/api/v1/push
    bearer_token: ${key}

# Prometheus: remote write
remote_write:
  - url: ${endpoint}/prometheus/api/v1/write
    authorization:
      credentials: ${key}`,
  };
}

const HOST_TABS = [
  { value: "host", label: "Host", file: "otelcol-config.yaml" },
  { value: "docker", label: "Containers", file: "otelcol-config.yaml" },
  { value: "postgres", label: "PostgreSQL", file: "otelcol-config.yaml" },
  { value: "mysql", label: "MySQL", file: "otelcol-config.yaml" },
  { value: "redis", label: "Redis", file: "otelcol-config.yaml" },
  { value: "nginx", label: "nginx", file: "otelcol-config.yaml" },
  { value: "traefik", label: "Traefik", file: "traefik.yml" },
  { value: "compose", label: "Docker Compose", file: "compose.yaml" },
] as const;

const TABS = [
  { value: "node", label: "Node.js" },
  { value: "python", label: "Python" },
  { value: "go", label: "Go" },
  { value: "collector", label: "Collector" },
  { value: "shippers", label: "Shippers" },
] as const;

export function ConnectPage() {
  const k = useConnectKey("observe");
  const origin = window.location.origin;
  const endpoint = `${origin}/ingest/observe`;
  const s = snippets(endpoint, k.secret() ?? KEY);
  const [tab, setTab] = useState<string>("node");
  const [hostTab, setHostTab] = useState<string>("host");
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Plug />} title="Connect" />
      <ConnectStatus module={observe}>
        <Panel
          icon={<KeyRound />}
          title="1. Get an Observe key"
          description="Apps keep the official OpenTelemetry SDKs or Collector; only the exporter points here. A key belongs to one project and can only send data."
        >
          <div className="flex flex-col gap-4">
            <ConnectKey k={k} label="Observe key" defaultName="OpenTelemetry" value={(key) => key} />
            <CodeBlock title="2. Set these in your app (.env)" language="shell" code={s.env} />
            <p className="m-0 text-sm text-ink-2">
              OTLP/HTTP, protobuf or JSON, gzip optional; the SDKs append /v1/traces, /v1/metrics and /v1/logs. OTLP/gRPC goes to the server address itself
              (OTEL_EXPORTER_OTLP_PROTOCOL=grpc, OTEL_EXPORTER_OTLP_ENDPOINT={origin}); a TLS proxy in front must pass HTTP/2 through. Set
              deployment.environment.name to the environment&apos;s slug so the environment switcher filters your data.
            </p>
          </div>
        </Panel>
        <Panel icon={<Code />} title="3. Set up the SDK" description="The SDKs read endpoint and key from the variables above.">
          <Tabs value={tab} onValueChange={setTab} items={TABS.map((t) => ({ value: t.value, label: t.label }))}>
            {TABS.map((t) => (
              <TabPanel key={t.value} value={t.value} className="pt-4">
                <CodeBlock code={s[t.value]} title={t.label} language={t.value === "collector" || t.value === "shippers" ? "yaml" : t.value} />
              </TabPanel>
            ))}
          </Tabs>
        </Panel>
        <Panel
          icon={<Server />}
          title="4. Servers and infrastructure (optional)"
          description="Host, container, PostgreSQL, MySQL, Redis, nginx and Traefik metrics fill their dashboards by themselves: one OpenTelemetry Collector per server or VM, Traefik sends directly. Prometheus exporters (node_exporter, cAdvisor, postgres_exporter, mysqld_exporter, redis_exporter, nginx-prometheus-exporter) work too, scraped by the Collector or by remote write (Shippers tab)."
        >
          <Tabs value={hostTab} onValueChange={setHostTab} items={HOST_TABS.map((t) => ({ value: t.value, label: t.label }))}>
            {HOST_TABS.map((t) => (
              <TabPanel key={t.value} value={t.value} className="pt-4">
                <CodeBlock code={s[t.value]} title={t.file} language="yaml" />
              </TabPanel>
            ))}
          </Tabs>
        </Panel>
        <AiPromptPanel
          description="Or copy a prompt for the coding assistant working in your app (Claude Code, Cursor, Codex, ...). It finds every process, logger and library, sets up the official OpenTelemetry SDKs with the exporter configured by env vars, bridges the logs, and reports what it changed."
          text={integrationPrompt(origin)}
        />
      </ConnectStatus>
    </div>
  );
}
