// SPDX-License-Identifier: MIT

export { createSecurity, consoleSink, webhookSink, hashEmail, deriveOutcome, isFailedAuth, isProbing, isScannerPath, normalizePolicy } from "./client.js";
export type { Security, SecurityOptions, CheckOptions, CountrySource, IpSource } from "./client.js";
export { DEFAULT_RULES, DEFAULT_POLICY, OPT_IN_RULES, parseIp, inCidr } from "./engine.js";
export { AI_AGENTS, AGENT_CATEGORIES, agentOf, type AgentCategory } from "./agents.js";
export { VERSION } from "./version.js";
export type * from "./types.js";
