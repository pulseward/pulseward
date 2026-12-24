// SPDX-License-Identifier: AGPL-3.0-only

import { useState, type ReactNode } from "react";
import { Link } from "react-router";
import { Check } from "lucide-react";
import { Drawer } from "@a31labs/rax/drawer";

export type SheetItem = { label: string; to: string; icon?: ReactNode; current?: boolean };

/** Phone navigation: a trigger opening a bottom sheet of grouped links; following one closes it. */
export function NavSheet({ title, groups, trigger }: { title: string; groups: { label?: string; items: SheetItem[] }[]; trigger: (open: () => void) => ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      {trigger(() => setOpen(true))}
      <Drawer open={open} onOpenChange={setOpen} side="bottom" title={title}>
        <div className="-mx-2 flex flex-col gap-4">
          {groups
            .filter((g) => g.items.length)
            .map((g, n) => (
              <div key={g.label ?? n}>
                {g.label && <div className="px-3 pb-1 text-sm font-semibold text-ink-2">{g.label}</div>}
                <ul aria-label={g.label ?? title}>
                  {g.items.map((i) => (
                    <li key={i.to}>
                      <Link
                        to={i.to}
                        onClick={() => setOpen(false)}
                        aria-current={i.current ? "page" : undefined}
                        className={`flex min-h-11 items-center gap-3 rounded-ctl px-3 py-2 hover:bg-surface-2 ${i.current ? "bg-surface-2 font-semibold text-ink" : "text-ink-2"}`}
                      >
                        <span aria-hidden className="grid size-5 shrink-0 place-items-center [&>svg]:size-5">
                          {i.icon}
                        </span>
                        <span className="min-w-0 flex-1 break-words">{i.label}</span>
                        {i.current && <Check aria-hidden className="size-4 shrink-0" />}
                      </Link>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
        </div>
      </Drawer>
    </>
  );
}
