// SPDX-License-Identifier: AGPL-3.0-only

package errors

import "github.com/pulseward/pulseward/apps/server/internal/config"

// Per-project event rate limit: a token bucket per project (internal/ratelimit).
const defaultRate = 50 // events per second and project, sustained; PULSEWARD_ERRORS_RATE_LIMIT

// envRate reads PULSEWARD_ERRORS_RATE_LIMIT (events per second and project, default 50, minimum 1).
func envRate() float64 { return float64(config.Int("PULSEWARD_ERRORS_RATE_LIMIT", defaultRate, 1)) }
