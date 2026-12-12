package updater

import (
	"os"
	"strings"
)

// Channel names how the running binary got onto disk (issue #508): the
// installers write a "<binary>.channel" stamp beside the binary, and /update
// reads it to decide whether an in-place replace is safe. The stamp records
// the LAST installer (a path installed by two channels keeps the later stamp)
// and is deliberately not rewritten by /update itself — the channel describes
// who owns the file, which an in-place self-update does not change: a forced
// in-place update of a pip-managed path stays pip-managed, and pip will still
// revert it on its next install.
type Channel string

const (
	// ChannelUnknown is a binary with no recognizable stamp: pre-stamp
	// installs, direct builds, hand-copied binaries. Fail-open — in-place
	// updates behave exactly as they did before issue #508.
	ChannelUnknown Channel = ""
	// ChannelInstallSh is an install.sh install (in-place update designed).
	ChannelInstallSh Channel = "install.sh"
	// ChannelPyPI is a pip/uv-installed wheel (the package manager owns it).
	ChannelPyPI Channel = "pypi"
	// ChannelNPM is an npm global install (the package manager owns it).
	ChannelNPM Channel = "npm"
)

// CurrentChannel reads the channel stamp beside the running binary
// ("<binary>.channel"). Unreadable or unrecognized content maps to
// ChannelUnknown — guessing "owned" would refuse updates for binaries milk
// cannot identify, and the force escape exists either way.
func CurrentChannel() Channel {
	dest, err := CurrentBinaryPath()
	if err != nil {
		return ChannelUnknown
	}
	return channelAt(dest)
}

// channelAt reads the stamp beside the binary at path. The file content is
// one line, "channel: <name>" — self-describing if a human opens it, and the
// prefix leaves room for future keys without breaking old readers.
func channelAt(binary string) Channel {
	b, err := os.ReadFile(binary + ".channel")
	if err != nil {
		return ChannelUnknown // no stamp: pre-#508 installs, direct builds
	}
	v, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "channel:")
	if !ok {
		return ChannelUnknown
	}
	switch ch := Channel(strings.TrimSpace(v)); ch {
	case ChannelInstallSh, ChannelPyPI, ChannelNPM:
		return ch
	}
	return ChannelUnknown // unrecognized value: fail open (in-place allowed)
}
