import { useState } from "react";
import { SlidersHorizontal } from "lucide-react";
import { Badge } from "@a31labs/rax/badge";
import { Dialog } from "@a31labs/rax/dialog";
import { FieldGroup } from "@a31labs/rax/field";
import { IconButton } from "@a31labs/rax/icon-button";
import { SegmentedControl } from "@a31labs/rax/segmented-control";
import { useMode } from "@a31labs/rax/theme-toggle";
import { useApi } from "@/kernel/data";
import { LogoMark } from "./logo";

const website = "https://pulseward.dev";
const repo = "https://github.com/pulseward/pulseward";
const releases = `${repo}/releases`;

/** A release build's version ("0.5.0") opens its release notes; dev and git describe builds the list. */
export function releaseURL(version: string): string {
  return /^\d+\.\d+\.\d+$/.test(version) ? `${releases}/tag/v${version}` : releases;
}

/** GET /api/v1/version; `latest` and `updateAvailable` only for instance admins, once the daily update check ran. */
type VersionInfo = { version: string; latest?: string; latestUrl?: string; updateAvailable?: boolean };

const iconLink = "inline-flex size-8 shrink-0 items-center justify-center rounded-ctl text-ink-3 hover:bg-surface-2 hover:text-ink";

/** Bottom of the sidebar: the product with its website and running version, the source, and the interface settings. */
export function SidebarFooter() {
  const info = useApi<VersionInfo>("/api/v1/version").data;
  const version = info?.version;
  return (
    <div className="flex items-center gap-1 text-sm">
      <a href={website} target="_blank" rel="noreferrer" className="flex min-w-0 items-center gap-2 rounded-ctl px-1.5 py-1 font-semibold text-ink-2 hover:bg-surface-2 hover:text-ink" title="pulseward.dev">
        <LogoMark size={16} className="shrink-0 text-accent" />
        Pulseward
      </a>
      {version && (
        <a
          href={releaseURL(version)}
          target="_blank"
          rel="noreferrer"
          className="truncate rounded-ctl px-1.5 py-1 text-ink-3 tabular-nums hover:bg-surface-2 hover:text-ink"
          aria-label={`Version ${version}, release notes`}
          title="Release notes"
        >
          {/^\d/.test(version) ? `v${version}` : version}
        </a>
      )}
      {info?.updateAvailable && info.latestUrl && (
        <a href={info.latestUrl} target="_blank" rel="noreferrer" className="shrink-0" aria-label={`Version ${info.latest} is available, release notes`} title={`Version ${info.latest} is available`}>
          <Badge tone="accent">Update</Badge>
        </a>
      )}
      <span className="ml-auto flex shrink-0 items-center">
        <a href={repo} target="_blank" rel="noreferrer" className={iconLink} aria-label="Pulseward on GitHub" title="Pulseward on GitHub">
          <GitHubMark />
        </a>
        <InterfaceSettings />
      </span>
    </div>
  );
}

// ponytail: lucide has no brand icons, so the GitHub mark (Octicons mark-github) is inlined here, the one exception to lucide-only.
function GitHubMark() {
  return (
    <svg viewBox="0 0 16 16" width={16} height={16} fill="currentColor" aria-hidden>
      <path d="M8 0c4.42 0 8 3.58 8 8a8.013 8.013 0 0 1-5.45 7.59c-.4.08-.55-.17-.55-.38 0-.27.01-1.13.01-2.2 0-.75-.25-1.23-.54-1.48 1.78-.2 3.65-.88 3.65-3.95 0-.88-.31-1.59-.82-2.15.08-.2.36-1.02-.08-2.12 0 0-.67-.22-2.2.82-.64-.18-1.32-.27-2-.27-.68 0-1.36.09-2 .27-1.53-1.03-2.2-.82-2.2-.82-.44 1.1-.16 1.92-.08 2.12-.51.56-.82 1.28-.82 2.15 0 3.06 1.86 3.75 3.64 3.95-.23.2-.44.55-.51 1.07-.46.21-1.61.55-2.33-.66-.15-.24-.6-.83-1.23-.82-.67.01-.27.38.01.53.34.19.73.9.82 1.13.16.45.68 1.31 2.69.94 0 .67.01 1.3.01 1.49 0 .21-.15.45-.55.38A7.995 7.995 0 0 1 0 8c0-4.42 3.58-8 8-8Z" />
    </svg>
  );
}

/** The interface settings button and its dialog: per browser, nothing goes to the server. */
export function InterfaceSettings() {
  const [open, setOpen] = useState(false);
  const { resolved, setMode } = useMode();
  const [density, setDensityState] = useState<Density>(() => (document.documentElement.dataset.density === "compact" ? "compact" : "default"));
  return (
    <>
      <IconButton variant="ghost" size="sm" label="Interface settings" icon={<SlidersHorizontal aria-hidden />} onClick={() => setOpen(true)} />
      <Dialog open={open} onOpenChange={setOpen} title="Interface" description="Saved in this browser.">
        <div className="flex flex-col gap-5">
          <FieldGroup label="Appearance">
            <SegmentedControl
              label="Appearance"
              value={resolved}
              onValueChange={setMode}
              items={[
                { value: "light", label: "Light" },
                { value: "dark", label: "Dark" },
              ]}
            />
          </FieldGroup>
          <FieldGroup label="Density" hint="Compact fits more rows and smaller controls on screen. Touch screens keep the larger sizes.">
            <SegmentedControl
              label="Density"
              value={density}
              onValueChange={(d) => {
                setDensity(d);
                setDensityState(d);
              }}
              items={[
                { value: "default", label: "Default" },
                { value: "compact", label: "Compact" },
              ]}
            />
          </FieldGroup>
        </div>
      </Dialog>
    </>
  );
}

type Density = "default" | "compact";

/** rax density on <html>, kept per browser (index.html applies it before first paint). */
function setDensity(d: Density) {
  if (d === "compact") document.documentElement.dataset.density = "compact";
  else delete document.documentElement.dataset.density;
  try {
    if (d === "compact") localStorage.setItem("pulseward:density", "compact");
    else localStorage.removeItem("pulseward:density");
  } catch {
    // ponytail: storage blocked, the density then lasts until reload
  }
}
