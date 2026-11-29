// SPDX-License-Identifier: AGPL-3.0-only

import type { ReactNode } from "react";
import { Link } from "react-router";
import { Copyable } from "./copy";
import { entityHref, type EntityKind } from "./module";

/** An inline text link: underlined, because colour alone does not mark a link. */
export const textLink = "text-accent-text underline underline-offset-2";

/**
 * An IP or end user linked to its entity page, with its copy button. `project` keeps the project
 * filter on the entity page; `display` replaces the shown text (e.g. a shortened value).
 */
export function EntityLink({ org, kind, value, project, display, className = "" }: { org: string; kind: EntityKind; value: string; project?: string | null; display?: ReactNode; className?: string }) {
  const ip = kind === "ip";
  return (
    <Copyable
      value={value}
      what={ip ? "IP address" : "user"}
      mono={ip}
      display={
        <Link to={entityHref(org, kind, value, project)} className={`${textLink} ${className}`} title={`${ip ? "IP" : "User"} ${value}`}>
          {display ?? value}
        </Link>
      }
    />
  );
}
