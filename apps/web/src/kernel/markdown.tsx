// SPDX-License-Identifier: AGPL-3.0-only

import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import { textLink } from "./entity-link";

const external = { className: textLink, target: "_blank", rel: "noopener noreferrer nofollow" };

const components: Components = {
  a: ({ href, children }) => (
    <a href={href} {...external}>
      {children}
    </a>
  ),
  // Images become links: viewing a comment loads nothing from other hosts (the CSP refuses it anyway).
  img: ({ src, alt }) =>
    typeof src === "string" ? (
      <a href={src} {...external}>
        {alt || src}
      </a>
    ) : null,
};

// Tailwind has no typography plugin here, so the elements are styled from the container with rax roles.
const prose = [
  "flex min-w-0 flex-col gap-2 break-words",
  "[&_p]:m-0 [&_p]:whitespace-pre-line", // single line breaks stay, as people type them
  "[&_ul]:m-0 [&_ul]:list-disc [&_ul]:pl-6 [&_ol]:m-0 [&_ol]:list-decimal [&_ol]:pl-6",
  "[&_h1]:m-0 [&_h1]:text-lg [&_h1]:font-semibold [&_h2]:m-0 [&_h2]:text-base [&_h2]:font-semibold",
  "[&_h3]:m-0 [&_h3]:text-base [&_h3]:font-semibold [&_h4]:m-0 [&_h4]:font-semibold",
  "[&_blockquote]:m-0 [&_blockquote]:border-l-2 [&_blockquote]:border-line [&_blockquote]:pl-3 [&_blockquote]:text-ink-2",
  "[&_code]:rounded [&_code]:bg-surface-2 [&_code]:px-1 [&_code]:font-mono [&_code]:text-sm",
  "[&_pre]:m-0 [&_pre]:overflow-x-auto [&_pre]:rounded [&_pre]:bg-surface-2 [&_pre]:p-3 [&_pre_code]:p-0",
  "[&_table]:block [&_table]:overflow-x-auto [&_table]:border-collapse [&_table]:text-sm",
  "[&_td]:border [&_td]:border-line [&_td]:px-2 [&_td]:py-1 [&_th]:border [&_th]:border-line [&_th]:px-2 [&_th]:py-1 [&_th]:text-left",
  "[&_hr]:m-0 [&_hr]:border-line",
].join(" ");

/**
 * Markdown written by members (comments), GitHub flavoured. Raw HTML is never rendered and
 * react-markdown drops unsafe URLs (javascript: and the like).
 */
export function Markdown({ text }: { text: string }) {
  return (
    <div className={prose}>
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={components}>
        {text}
      </ReactMarkdown>
    </div>
  );
}
