//go:build !windows

package main

// ensureUTF8Console is Windows-only: unix terminals are UTF-8 by convention
// and there is no console code page to set.
func ensureUTF8Console() bool { return false }
