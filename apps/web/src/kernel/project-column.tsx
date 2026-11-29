// SPDX-License-Identifier: AGPL-3.0-only

import { Link, useSearchParams } from "react-router";
import type { Column } from "@a31labs/rax/data-table";
import { textLink } from "./entity-link";

/** A row's project, linking to the same view filtered by it (keeping the other filters). */
export function ProjectCell({ slug }: { slug: string }) {
  const [params] = useSearchParams();
  const next = new URLSearchParams(params);
  next.set("project", slug);
  next.delete("cursor");
  return (
    <Link to={`?${next}`} className={textLink} title={`Show only ${slug}`}>
      {slug}
    </Link>
  );
}

/** Adds a sortable, hideable Project column after the first one when `show` (rows of several projects). */
export function withProjectColumn<T extends { project: string }>(show: boolean, cols: Column<T>[]): Column<T>[] {
  if (!show) return cols;
  const col: Column<T> = { id: "project", hideBelow: "md", header: "Project", hideable: true, sortValue: (r) => r.project, cell: (r) => <ProjectCell slug={r.project} /> };
  return [cols[0]!, col, ...cols.slice(1)];
}
