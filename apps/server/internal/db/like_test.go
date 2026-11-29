// SPDX-License-Identifier: AGPL-3.0-only

package db

import "testing"

func TestContains(t *testing.T) {
	if got := Contains(`50%_a\b`); got != `%50\%\_a\\b%` {
		t.Fatal(got)
	}
}
