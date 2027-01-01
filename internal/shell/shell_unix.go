//go:build !windows

package shell

func resolve() (string, []string) { return "sh", []string{"-c"} }

// Describe names the shell for the pane's identity note.
func Describe() string { return "sh" }

// Note is empty on unix: the shell is always POSIX.
func Note() string { return "" }
