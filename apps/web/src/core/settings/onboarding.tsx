// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type FormEvent } from "react";
import { useNavigate, useParams } from "react-router";
import { Alert } from "@a31labs/rax/alert";
import { Badge } from "@a31labs/rax/badge";
import { Button } from "@a31labs/rax/button";
import { KeyValueList } from "@a31labs/rax/key-value-list";
import { PageHeader } from "@a31labs/rax/page-header";
import { Panel } from "@a31labs/rax/panel";
import { Spinner } from "@a31labs/rax/spinner";
import { Steps } from "@a31labs/rax/steps";
import { api, ApiError, orgPath } from "@/kernel/api";
import { LoadError } from "@/kernel/data";
import { useSession } from "@/kernel/context";
import { ErrorAlert, NameSlugFields, roleLabel, useAction, useApi, type Org, type Project } from "./lib";

/** /new: create an organization, then its first project, then its Connect page. */
export function NewOrgPage() {
  const navigate = useNavigate();
  const [org, setOrg] = useState<Org | null>(null);
  const [v, setV] = useState({ name: "", slug: "" });
  const [touched, setTouched] = useState(false);
  const act = useAction();

  const submit = (e: FormEvent) => {
    e.preventDefault();
    void act.run(async () => {
      if (!org) {
        const res = await api<{ org: Org }>("/api/v1/orgs", { method: "POST", body: v });
        setOrg(res.org);
        setV({ name: "", slug: "" });
        setTouched(false);
        return;
      }
      const res = await api<{ project: Project }>(`${orgPath(org.slug)}/projects`, { method: "POST", body: v });
      navigate(`/${org.slug}/connect?project=${encodeURIComponent(res.project.slug)}`); // the next step: connect the app
    });
  };

  return (
    <div className="mx-auto flex w-full max-w-xl flex-col gap-6 p-6">
      <PageHeader title="New organization" />
      <Steps
        items={[
          { label: "Organization", status: org ? "done" : "current" },
          { label: "First project", status: org ? "current" : "todo" },
        ]}
      />
      <form onSubmit={submit}>
        <Panel
          title={org ? `First project in ${org.name}` : "Create an organization"}
          description={
            org
              ? "A project groups the errors, telemetry and security events of one application. It starts with production, staging and development environments."
              : "Organizations hold your projects and members."
          }
          footer={
            <Button variant="primary" type="submit" loading={act.busy}>
              {org ? "Create project" : "Create organization"}
            </Button>
          }
        >
          <div className="flex flex-col gap-5">
            <ErrorAlert message={act.message} />
            <NameSlugFields
              name={v.name}
              slug={v.slug}
              field={act.field}
              autoSlug={!touched}
              onChange={(name, slug) => {
                if (name === v.name && slug !== v.slug) setTouched(true);
                setV({ name, slug });
              }}
            />
          </div>
        </Panel>
      </form>
    </div>
  );
}

type InvitationInfo = { orgName: string; email: string; role: string };

/** Accepting needs a verified address (while email is configured): explains it and sends the link again. */
function UnverifiedAlert({ message }: { message: string }) {
  const [sent, setSent] = useState(false);
  const a = useAction();
  const resend = () =>
    a.run(async () => {
      await api("/api/v1/account/verify-email", { method: "POST" });
      setSent(true);
    });
  return (
    <Alert tone="warn" title="Verify your email address first">
      <div className="flex flex-col gap-3">
        <p>{message}</p>
        {a.message && <p className="text-danger-ink">{a.message}</p>}
        {sent ? (
          <p>A new link is on its way. Open it, then come back to this page to join.</p>
        ) : (
          <div>
            <Button size="sm" onClick={resend} loading={a.busy}>
              Send the link again
            </Button>
          </div>
        )}
      </div>
    </Alert>
  );
}

/** /invite/:token: shows the invitation; signed-in users with the invited email accept it. */
export function InvitePage() {
  const { token = "" } = useParams();
  const navigate = useNavigate();
  const { user, refresh } = useSession();
  const inv = useApi<InvitationInfo>(`/api/v1/invitations/${encodeURIComponent(token)}`);
  const act = useAction();
  const here = `/invite/${encodeURIComponent(token)}`;

  const accept = () =>
    act.run(async () => {
      const res = await api<{ org: Org }>(`/api/v1/invitations/${encodeURIComponent(token)}/accept`, { method: "POST" });
      navigate(`/${res.org.slug}`);
    });

  const signOutAndSignIn = () =>
    act.run(async () => {
      await api("/api/v1/auth/logout", { method: "POST" }).catch(() => {}); // signed out either way
      await refresh();
      navigate(`/login?redirect=${encodeURIComponent(here)}`);
    });

  let body;
  if (inv.state === "loading") body = <Spinner />;
  else if (inv.error && !(inv.error instanceof ApiError && inv.error.status === 404))
    body = <LoadError title="Could not load the invitation" error={inv.error} retry={inv.reload} />;
  else if (inv.state === "error" || !inv.data)
    body = <Alert tone="warn">This invitation does not exist, has expired or was already used. Ask for a new one.</Alert>;
  else {
    const mismatch = user && user.email.toLowerCase() !== inv.data.email.toLowerCase();
    body = (
      <div className="flex flex-col gap-5">
        <KeyValueList
          items={[
            { key: "Organization", value: inv.data.orgName },
            { key: "Role", value: <Badge>{roleLabel(inv.data.role)}</Badge> },
            { key: "Invited email", value: inv.data.email },
          ]}
        />
        {act.error?.code === "email_unverified" ? <UnverifiedAlert message={act.error.message} /> : <ErrorAlert message={act.message} />}
        {!user ? (
          <div className="flex flex-wrap gap-3">
            <Button variant="primary" onClick={() => navigate(`/register?invite=${encodeURIComponent(token)}`)}>
              Create an account
            </Button>
            <Button onClick={() => navigate(`/login?redirect=${encodeURIComponent(here)}`)}>Sign in</Button>
          </div>
        ) : mismatch ? (
          <Alert tone="warn">
            <div className="flex flex-col items-start gap-3">
              <p className="m-0">
                You are signed in as {user.email}, but this invitation is for {inv.data.email}. Sign in with that address to accept it.
              </p>
              <Button size="sm" loading={act.busy} onClick={() => void signOutAndSignIn()}>
                Sign out and use the invited address
              </Button>
            </div>
          </Alert>
        ) : (
          <div>
            <Button variant="primary" loading={act.busy} onClick={() => void accept()}>
              Join {inv.data.orgName}
            </Button>
          </div>
        )}
      </div>
    );
  }

  return (
    <div className="mx-auto flex w-full max-w-xl flex-col gap-6 p-6">
      <PageHeader title="Invitation" />
      <Panel title="You have been invited">{body}</Panel>
    </div>
  );
}
