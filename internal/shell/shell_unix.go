//go:build !windows

package shell

func resolve() (string, []string) { return "sh", []string{"-c"} }

// Note is empty on unix: the shell is always POSIX.
func Note() string { return "" }
