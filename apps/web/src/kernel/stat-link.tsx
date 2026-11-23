import { Link } from "react-router";
import { Stat, type StatProps } from "@a31labs/rax/stat";

/** A rax Stat whose whole card links to the rows it counts (stretched link, like rax Card). Without `to` a plain Stat. */
export function StatLink({ to, label, value, className = "", ...rest }: StatProps & { to?: string }) {
  if (!to) return <Stat label={label} value={value} className={className} {...rest} />;
  return (
    <Stat
      {...rest}
      label={label}
      className={`relative hover:border-ink-3 has-[a:focus-visible]:outline-2 has-[a:focus-visible]:outline-offset-2 has-[a:focus-visible]:outline-focus ${className}`}
      value={
        <Link to={to} aria-label={`${label}: ${String(value)}`} className="text-inherit no-underline outline-none after:absolute after:inset-0 after:content-['']">
          {value}
        </Link>
      }
    />
  );
}
