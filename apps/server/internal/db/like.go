// SPDX-License-Identifier: AGPL-3.0-only

package db

import "strings"

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// EscapeLike escapes the LIKE/ILIKE wildcards in s (default escape character \).
func EscapeLike(s string) string { return likeEscaper.Replace(s) }

// Contains is a substring pattern of s for LIKE/ILIKE.
func Contains(s string) string { return "%" + EscapeLike(s) + "%" }
