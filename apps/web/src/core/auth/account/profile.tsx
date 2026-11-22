import { useState, type FormEvent } from "react";
import { Alert } from "@a31labs/rax/alert";
import { Button } from "@a31labs/rax/button";
import { Field } from "@a31labs/rax/field";
import { Input } from "@a31labs/rax/input";
import { Panel } from "@a31labs/rax/panel";
import { api } from "@/kernel/api";
import { useSession } from "@/kernel/context";
import { useAction } from "../lib";

export function ProfilePage() {
  const session = useSession();
  const user = session.user;
  const [name, setName] = useState(user?.name ?? "");
  const [saved, setSaved] = useState(false);
  const a = useAction();
  if (!user) return null;

  function submit(e: FormEvent) {
    e.preventDefault();
    setSaved(false);
    a.run(async () => {
      await api("/api/v1/account", { method: "PATCH", body: { name } });
      await session.refresh();
      setSaved(true);
    });
  }

  return (
    <Panel title="Profile">
      <form onSubmit={submit} className="flex flex-col gap-5" noValidate>
        {a.message && <Alert tone="danger">{a.message}</Alert>}
        {saved && <Alert tone="ok">Profile saved.</Alert>}
        <Field label="Name" error={a.fields.name}>
          <Input autoComplete="name" value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field label="Email" hint="The email address cannot be changed yet.">
          <Input type="email" value={user.email} readOnly />
        </Field>
        <div>
          <Button type="submit" variant="primary" loading={a.busy}>
            Save
          </Button>
        </div>
      </form>
    </Panel>
  );
}
