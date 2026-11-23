import { Link } from "react-router";
import { ButtonLink as RaxButtonLink, type ButtonLinkProps } from "@a31labs/rax/button";

/** Navigation that looks like a button: rax ButtonLink rendered as a react-router Link. */
export function ButtonLink({ to, ...rest }: Omit<ButtonLinkProps, "href" | "renderLink"> & { to: string }) {
  return <RaxButtonLink {...rest} href={to} renderLink={({ href, ...p }) => <Link to={href} {...p} />} />;
}
