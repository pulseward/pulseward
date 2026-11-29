// SPDX-License-Identifier: AGPL-3.0-only

import type { SVGProps } from "react";

/** One stroke on a 24 grid: the shield's right wall turns inward and becomes the heartbeat, the tail leaves an opening. */
const MARK = "M16 19a14 14 0 0 1-4 3C7 20 4 16.5 4 11V5l8-3 8 3v6h-3l-2 4-2.75-8-2.25 4H8.5";

type MarkProps = Omit<SVGProps<SVGSVGElement>, "children"> & { size?: number };

/** The Pulseward symbol in `currentColor`; colour it with a text class such as `text-accent`. Decorative unless given an aria-label. */
export function LogoMark({ size = 20, ...props }: MarkProps) {
  return (
    <svg
      viewBox="0 0 24 24"
      width={size}
      height={size}
      fill="none"
      stroke="currentColor"
      strokeWidth={2.5}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden={props["aria-label"] ? undefined : true}
      {...props}
    >
      <path d={MARK} />
    </svg>
  );
}

/** Mark in the accent colour plus the "Pulseward" wordmark; `size` is the mark size, the wordmark scales with it. */
export function Logo({ size = 20, className }: { size?: number; className?: string }) {
  return (
    <span className={`inline-flex items-center font-semibold tracking-[-0.015em] text-ink ${className ?? ""}`} style={{ gap: size * 0.35, fontSize: size * 0.75 }}>
      <LogoMark size={size} className="shrink-0 text-accent" />
      <span>Pulseward</span>
    </span>
  );
}
