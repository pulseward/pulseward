// SPDX-License-Identifier: AGPL-3.0-only

import { Link } from "react-router";
import { textLink } from "./entity-link";
import { Alert } from "@a31labs/rax/alert";
import { Checkbox } from "@a31labs/rax/checkbox";
import { orgPath } from "./api";
import { useTenant } from "./context";
import { useApi } from "./data";
import { fmtDateTime } from "./format";

/** A notification channel of the org (core/notify `GET /notify/channels`): never hosts, URLs or secrets. */
export type Channel = { id: string; name: string; type: string; enabled: boolean };

/** The org's notification channels for an alert rule's picker and channel columns. */
export function useChannels() {
  const { org, can } = useTenant();
  const res = useApi<{ channels: Channel[] }>(can("notify.channels.view") ? `${orgPath(org.slug)}/notify/channels` : null);
  const list = res.data?.channels ?? [];
  return {
    list,
    loaded: !!res.data,
    error: res.error,
    /** A channel's name; "Deleted channel" for an ID the org no longer has. */
    name: (id: string) => (res.data ? (list.find((c) => c.id === id)?.name ?? "Deleted channel") : "…"),
    /** Where a new channel is created (Organization settings > Notifications, the form open). */
    newHref: `/${org.slug}/settings/notifications?edit=new`,
  };
}

export type Channels = ReturnType<typeof useChannels>;

/** How to create the first channel; nothing while the org has channels (or they are still loading). */
export function NoChannels({ channels }: { channels: Channels }) {
  if (!channels.loaded || channels.list.length > 0) return null;
  return (
    <Alert tone="info" title="No notification channels yet">
      Alerts go to the organization's channels (Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn, Email, PagerDuty, ntfy, Telegram, Push, or a coding agent).{" "}
      <Link to={channels.newHref} className={textLink}>
        Create a channel
      </Link>{" "}
      in Organization settings, then pick it in a rule.
    </Alert>
  );
}

type ActiveSilence = { id: string; name: string; endsAt: string; sources: string[]; projectIds: string[]; state: string };

/**
 * For alert pages: a warning while a silence (core/notify `GET /notify/silences`) holds back this
 * product's notifications in the current scope, else one line on where to add one. `source` is the
 * product's module ID (none = any product).
 */
export function SilenceHint({ source }: { source?: string }) {
  const { org, project, can } = useTenant();
  const res = useApi<{ silences: ActiveSilence[] }>(can("notify.channels.view") ? `${orgPath(org.slug)}/notify/silences` : null);
  const href = `/${org.slug}/settings/notifications#silences`;
  const active = (res.data?.silences ?? []).filter(
    (s) =>
      s.state === "active" &&
      (!source || s.sources.length === 0 || s.sources.includes(source)) &&
      (!project || s.projectIds.length === 0 || s.projectIds.includes(project.id)),
  );
  if (active.length > 0) {
    const until = new Date(Math.max(...active.map((s) => Date.parse(s.endsAt))));
    return (
      <Alert tone="warn" title={active.length === 1 ? `Notifications are silenced: ${active[0]!.name || "Untitled silence"}` : `${active.length} silences are active`}>
        Alerts still fire and show here, but their notifications are held back until {fmtDateTime(until.toISOString())}.{" "}
        <Link to={href} className={textLink}>
          See the silences
        </Link>
      </Alert>
    );
  }
  return (
    <p className="m-0 text-sm text-ink-2">
      Pausing alerts for a deployment or an incident?{" "}
      <Link to={href} className={textLink}>
        Add a silence
      </Link>{" "}
      in Organization settings: it holds back notifications of the whole organization, a product or a project for a while.
    </p>
  );
}

/** Checkboxes of the org's channels, or how to create the first one. Wrap it in a rax `FieldGroup` with the rule's field error. */
export function ChannelPicker({ channels, value, onChange }: { channels: Channels; value: string[]; onChange: (ids: string[]) => void }) {
  return (
    <div className="flex flex-col gap-2">
      {channels.error ? (
        <Alert tone="danger" title="Could not load the notification channels">
          {channels.error.message}
        </Alert>
      ) : channels.loaded && channels.list.length === 0 ? (
        <NoChannels channels={channels} />
      ) : (
        <>
          {channels.list.map((c) => (
            <Checkbox
              key={c.id}
              label={`${c.name} (${c.type})${c.enabled === false ? ", disabled" : ""}`}
              checked={value.includes(c.id)}
              onCheckedChange={(on) => onChange(on ? [...value, c.id] : value.filter((x) => x !== c.id))}
            />
          ))}
          {channels.loaded && (
            <Link to={channels.newHref} className={`text-sm ${textLink}`}>
              Add a channel
            </Link>
          )}
        </>
      )}
    </div>
  );
}
