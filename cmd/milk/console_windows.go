//go:build windows

package main

import "golang.org/x/sys/windows"

// ensureUTF8Console makes milk's own output render correctly in a legacy
// Windows console. Go always writes UTF-8 bytes, but conhost decodes the
// console buffer through the active code page (OEM: 437/850/1252 on most
// installs — measured ibm850 on a stock Windows 11 box), so any non-ASCII
// byte sequence renders as mojibake. Setting the console to UTF-8 (65001)
// fixes the TUI and one-shot output in place; Windows Terminal already
// defaults to UTF-8, where the call is a harmless no-op.
//
// Scope and side effects, deliberate:
//   - It applies only when milk's stdout is a real console (a redirected
//     pipe returns ERROR_INVALID_HANDLE and we return false) — piping to a
//     file or another program is byte-identical UTF-8 either way.
//   - The console code page is shared with the hosting console (the parent
//     shell sees it too). That is the standard trade-off for Windows CLIs
//     and strictly an upgrade: 65001 renders both ASCII and UTF-8, while
//     the OEM code page renders only ASCII correctly.
//   - Consumers that decode the *pipe* (PowerShell 5.1's [Console]::OutputEncoding,
//     measured ibm850) are their own process's setting — see the Windows note
//     in the getting-started docs; nothing a child process writes can change it.
func ensureUTF8Console() bool {
	if err := windows.SetConsoleCP(65001); err != nil {
		return false // not a console (redirected/pipe/service) — nothing to do
	}
	_ = windows.SetConsoleOutputCP(65001)
	return true
}
