package ui

// strip removes terminal escape sequences from s.
func strip(s string) string { return escRe.ReplaceAllString(s, "") }
