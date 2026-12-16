package fnos

import (
	"strconv"
	"strings"
)

// CronValid reproduces the validation the bridge applies: exactly five
// whitespace-separated fields and every field must be a valid cron field
// (croniter.is_valid equivalence for standard 5-field expressions).
//
// Supported field syntax: "*", "*/n", "a", "a-b", "a-b/n", comma lists, and the
// standard month/weekday names (jan..dec, sun..sat). Steps must be positive.
func CronValid(expr string) bool {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return false
	}
	bounds := [5][2]int{{0, 59}, {0, 23}, {1, 31}, {1, 12}, {0, 7}}
	names := [5]map[string]int{
		nil,
		nil,
		nil,
		{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
			"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12},
		{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6},
	}
	for index, field := range fields {
		if !cronFieldValid(field, bounds[index][0], bounds[index][1], names[index]) {
			return false
		}
	}
	return true
}

func cronFieldValid(field string, low, high int, names map[string]int) bool {
	if field == "" {
		return false
	}
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return false
		}
		if !cronPartValid(part, low, high, names) {
			return false
		}
	}
	return true
}

func cronPartValid(part string, low, high int, names map[string]int) bool {
	step := 1
	base := part
	if slash := strings.Index(part, "/"); slash >= 0 {
		base = part[:slash]
		stepText := part[slash+1:]
		parsed, err := strconv.Atoi(stepText)
		if err != nil || parsed <= 0 {
			return false
		}
		step = parsed
	}
	if base == "" {
		return false
	}
	if base == "*" {
		return true
	}
	if dash := strings.Index(base, "-"); dash >= 0 {
		left, okLeft := cronValue(base[:dash], low, high, names)
		right, okRight := cronValue(base[dash+1:], low, high, names)
		return okLeft && okRight && left <= right && step > 0
	}
	_, ok := cronValue(base, low, high, names)
	return ok
}

func cronValue(text string, low, high int, names map[string]int) (int, bool) {
	if names != nil {
		if mapped, ok := names[strings.ToLower(text)]; ok {
			return mapped, true
		}
	}
	value, err := strconv.Atoi(text)
	if err != nil {
		return 0, false
	}
	if value < low || value > high {
		return 0, false
	}
	return value, true
}
