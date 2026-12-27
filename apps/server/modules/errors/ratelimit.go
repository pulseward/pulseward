// SPDX-License-Identifier: AGPL-3.0-only

package errors

import "github.com/pulseward/pulseward/apps/server/kernel"

// Per-project event rate limit: a token bucket per project (internal/ratelimit).
const defaultRate = 50 // events per second and project, sustained; PULSEWARD_ERRORS_RATE_LIMIT

var rate = kernel.NewSetting("errors.rate_limit", "Errors: events per second and project", "PULSEWARD_ERRORS_RATE_LIMIT", defaultRate, 1, 1_000_000)
