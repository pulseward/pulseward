import { Outlet, useLocation, useNavigate } from "react-router";
import { PageHeader } from "@a31labs/rax/page-header";
import { Tabs } from "@a31labs/rax/tabs";

const tabs = [
  { value: "profile", label: "Profile" },
  { value: "security", label: "Security" },
  { value: "linked", label: "Linked accounts" },
  { value: "sessions", label: "Sessions" },
];

export function AccountLayout() {
  const { pathname } = useLocation();
  const navigate = useNavigate();
  const current = tabs.find((t) => pathname.startsWith(`/account/${t.value}`))?.value ?? "profile";
  return (
    <div className="flex flex-col gap-6">
      <PageHeader title="Account" />
      <Tabs value={current} onValueChange={(v) => navigate(`/account/${v}`)} items={tabs} />
      <div className="flex flex-col gap-6 max-w-3xl">
        <Outlet />
      </div>
    </div>
  );
}
