// SPDX-License-Identifier: AGPL-3.0-only

import { Outlet, useLocation, useNavigate, useResolvedPath } from "react-router";
import { UserRound } from "lucide-react";
import { PageHeader } from "@a31labs/rax/page-header";
import { Tabs } from "@a31labs/rax/tabs";
import { useSession } from "@/kernel/context";

const tabs = [
  { value: "profile", label: "Profile" },
  { value: "security", label: "Security" },
  { value: "linked", label: "Linked accounts" },
  { value: "sessions", label: "Sessions" },
  { value: "notifications", label: "Notifications" },
  { value: "tokens", label: "API tokens" },
  { value: "api", label: "API reference" },
];

export function AccountLayout() {
  const { pathname } = useLocation();
  const navigate = useNavigate();
  const { user } = useSession();
  const items = user?.instanceAdmin ? [...tabs, { value: "admin", label: "Instance admin" }] : tabs;
  // /account or /:org/settings/account: the pages are mounted at both.
  const base = useResolvedPath(".").pathname;
  const current = items.find((t) => pathname.startsWith(`${base}/${t.value}`))?.value ?? "profile";
  return (
    <div className="flex flex-col gap-6">
      <PageHeader icon={<UserRound />} title="Account" />
      <Tabs value={current} onValueChange={(v) => navigate(`${base}/${v}`)} items={items} />
      <div className={`flex flex-col gap-6 ${/^\/(admin|api|sessions|linked|tokens)/.test(pathname.slice(base.length)) ? "" : "max-w-3xl"}`}>
        <Outlet />
      </div>
    </div>
  );
}
