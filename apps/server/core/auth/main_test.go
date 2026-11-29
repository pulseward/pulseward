// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"os"
	"testing"
)

// TestMain unsets the GeoIP database so tests do not depend on a developer's .env: clientinfo
// opens PULSEWARD_GEOIP_DB once per process, and the geoip endpoint test expects no database.
func TestMain(m *testing.M) {
	os.Unsetenv("PULSEWARD_GEOIP_DB")
	os.Exit(m.Run())
}
