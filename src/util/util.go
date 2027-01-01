// Package util holds small helpers shared by the server and its tools.
package util

import "os"

// EnvOr returns an environment variable, or def if it is unset or empty.
func EnvOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// TruncateRunes clips s to at most n runes without splitting a character.
func TruncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}
