import { useState } from "react";
import { Code, KeyRound, Plug } from "lucide-react";
import { CodeBlock } from "@a31labs/rax/code-block";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Tabs, TabPanel } from "@a31labs/rax/tabs";
import { AiPromptPanel } from "@/kernel/ai-prompt";
import { ConnectKey, useConnectKey } from "@/kernel/connect-key";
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
receivers:
  otlp:
    protocols:
      grpc:
      http:

processors:
  batch:

exporters:
  otlphttp/pulseward:
    endpoint: ${endpoint}
    headers:
      Authorization: Bearer \${env:PULSEWARD_OBSERVE_KEY}

service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlphttp/pulseward]
    metrics:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlphttp/pulseward]
    logs:
      receivers: [otlp]
      processors: [batch]
      exporters: [otlphttp/pulseward]`,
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
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<Plug />} title="Connect" />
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
      <AiPromptPanel
        description="Or copy a prompt for the coding assistant working in your app (Claude Code, Cursor, Codex, ...). It finds every process, logger and library, sets up the official OpenTelemetry SDKs with the exporter configured by env vars, bridges the logs, and reports what it changed."
        text={integrationPrompt(origin)}
      />
    </div>
  );
}
