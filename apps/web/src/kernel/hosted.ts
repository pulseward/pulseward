/**
 * On a custom domain the server renders one public page at "/" and names its path in
 * <meta name="pulseward-page"> (internal/webui CustomHosts, e.g. "/status/acme"); null elsewhere.
 */
export const hostedPage: string | null = document.querySelector<HTMLMetaElement>('meta[name="pulseward-page"]')?.content || null;
