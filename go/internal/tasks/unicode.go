package tasks

import (
	"strings"

	"golang.org/x/text/cases"
)

// Casefold mirrors Python str.casefold() (full Unicode case folding, e.g.
// "Straße" -> "strasse", "İ" -> "i\u0307"). ASCII uses a fast lower-case path.
// It backs both Go path normalization and the SQLite `casefold` function.
func Casefold(value string) string {
	if value == "" {
		return ""
	}
	ascii := true
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToLower(value)
	}
	return cases.Fold().String(value)
}
