// SPDX-License-Identifier: AGPL-3.0-only

import { Bell, BookOpen, KeyRound, KeySquare, MonitorSmartphone, ShieldCheck, UserRound } from "lucide-react";

export const accountNav = [
  { label: "Profile", path: "profile", icon: UserRound },
  { label: "Security", path: "security", icon: ShieldCheck },
  { label: "Linked accounts", path: "linked", icon: KeyRound },
  { label: "Sessions", path: "sessions", icon: MonitorSmartphone },
  { label: "Notifications", path: "notifications", icon: Bell },
  { label: "API tokens", path: "tokens", icon: KeySquare },
  { label: "API reference", path: "api", icon: BookOpen },
];
