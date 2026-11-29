// SPDX-License-Identifier: AGPL-3.0-only

import { useEffect, useState, type CSSProperties } from "react";
import { ButtonLink } from "@a31labs/rax/button";
import { ArrowLeft } from "lucide-react";
import { Alert } from "@a31labs/rax/alert";
import { Skeleton } from "@a31labs/rax/skeleton";
import { ApiReferenceReact } from "@scalar/api-reference-react";
import "@scalar/api-reference-react/style.css";
import { api } from "@/kernel/api";

/**
 * Account > API reference > Explorer: the routes as OpenAPI (GET /api/v1/openapi.json, what the
 * session or token may call) in Scalar, to try requests. Requests go to this server only and carry
 * the session (plus the CSRF header) unless a token is entered. Scalar's hosted extras (fonts,
 * client app, agent, MCP, telemetry) are off: nothing leaves the instance.
 */
export function ApiExplorerPage() {
  const [spec, setSpec] = useState<Record<string, unknown> | null>(null);
  const [error, setError] = useState<string>();
  useEffect(() => {
    const ac = new AbortController();
    api<Record<string, unknown>>("/api/v1/openapi.json", { signal: ac.signal }).then(setSpec, (e: Error) => !ac.signal.aborted && setError(e.message));
    return () => ac.abort();
  }, []);
  const dark = document.documentElement.dataset.mode === "dark"; // ponytail: read once; reload after toggling the theme
  return (
    <>
      <div>
        <ButtonLink href="/account/api" variant="ghost" size="sm">
          <ArrowLeft aria-hidden /> API reference
        </ButtonLink>
      </div>
      {error ? (
        <Alert tone="danger" title="Could not load the API description">
          {error}
        </Alert>
      ) : !spec ? (
        <Skeleton width="100%" className="h-96" />
      ) : (
        // A wider sidebar with larger entries than Scalar's default (288px, 14px), so long paths fit and read well. No overflow
        // clipping here: Scalar's sidebar is sticky (below the shell's 56px top bar) and scrolls on its own, so it runs as long as the page.
        <div className="rounded-panel border border-line" style={{ "--scalar-sidebar-width": "360px", "--scalar-custom-header-height": "56px" } as CSSProperties}>
          <ApiReferenceReact
            configuration={{
              content: spec,
              withDefaultFonts: false,
              hideClientButton: true,
              showDeveloperTools: "never",
              telemetry: false,
              agent: { disabled: true },
              mcp: { disabled: true },
              hideDarkModeToggle: true,
              forceDarkModeState: dark ? "dark" : "light",
              documentDownloadType: "json",
              customCss: ".t-doc__sidebar { --scalar-font-size-3: 16px; --scalar-small: 16px; --scalar-mini: 15px; --scalar-micro: 13px; }",
              // Session requests need the CSRF header like every dashboard call (a token skips it).
              onBeforeRequest: ({ request, requestBuilder }) => (requestBuilder ?? request).headers.set("X-Requested-With", "pulseward"),
            }}
          />
        </div>
      )}
    </>
  );
}
