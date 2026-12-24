// SPDX-License-Identifier: AGPL-3.0-only

// Token scope presets, apart from the token page so the Connect page's setup token does not pull it in.

/**
 * "App setup": what core/mcp/guide.md's workflow needs (read everything; create projects,
 * environments, keys, channels, monitors, status pages, alert rules, filters and privacy rules), never
 * security actions, the Security policy, project deletion, members or org security. Some manage
 * permissions still reach further (they also revoke keys and delete issues). Keep it in step with
 * guide.md.
 */
export const SETUP_SCOPES = [
  "*.*.view",
  "tenancy.projects.manage",
  "tenancy.environments.manage",
  "tenancy.keys.manage",
  "notify.channels.manage",
  "errors.settings.manage",
  "observe.alerts.manage",
  "observe.settings.manage",
  "uptime.monitors.manage",
  "uptime.settings.manage",
  "uptime.statuspages.manage",
  "security.alerts.manage",
];

/** "Triage": read everything, resolve and comment on issues, triage findings, assign incidents (core/mcp/debug.md). */
export const TRIAGE_SCOPES = ["*.*.view", "errors.issues.manage", "security.findings.manage", "uptime.incidents.manage"];

/**
 * "Security agent": read everything, assess findings, and block a finding's IP or account for a limited time in
 * projects whose Security policy allows it (server: modules/security/contain.go). It cannot close findings.
 */
export const SECURITY_AGENT_SCOPES = ["*.*.view", "security.findings.comment", "security.actions.contain"];

/**
 * "AI assistant": `SETUP_SCOPES` plus the manage scopes of `TRIAGE_SCOPES`, for a setup token whose
 * assistant also maintains the apps afterwards (the fix and check prompts of core/mcp/debug.md; analyze only reads).
 */
export const MAINTAIN_SCOPES = [...new Set([...SETUP_SCOPES, ...TRIAGE_SCOPES])];
