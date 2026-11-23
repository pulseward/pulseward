import { Link } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Checkbox } from "@a31labs/rax/checkbox";
import { orgPath } from "./api";
import { useTenant } from "./context";
import { useApi } from "./data";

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
      Alerts go to the organization's channels (Slack, Discord, Teams, Google Chat, Generic webhook, Alphorn).{" "}
      <Link to={channels.newHref} className="text-accent-text underline underline-offset-2">
        Create a channel
      </Link>{" "}
      in Organization settings, then pick it in a rule.
    </Alert>
  );
}

/** Checkboxes of the org's channels, or how to create the first one. `error`: the rule's field error. */
export function ChannelPicker({ channels, value, onChange, error }: { channels: Channels; value: string[]; onChange: (ids: string[]) => void; error?: string }) {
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
            <Link to={channels.newHref} className="text-sm text-accent-text underline underline-offset-2">
              Add a channel
            </Link>
          )}
        </>
      )}
      {error && <p className="m-0 text-sm text-danger-ink">{error}</p>}
    </div>
  );
}
