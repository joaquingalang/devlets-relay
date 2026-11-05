package ui

import "regexp"

var escRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// strip removes terminal escape sequences from s.
func strip(s string) string { return escRe.ReplaceAllString(s, "") }
