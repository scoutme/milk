package updater

import (
	"os"
	"path/filepath"
	"testing"
)

// TestChannelAt_Stamps pins issue #508's stamp parsing: every installer's
// value round-trips, and anything else (missing file, no prefix, unknown
// value) fails OPEN to ChannelUnknown — an unrecognized stamp must never
// refuse an update, or a future channel could brick /update on old binaries.
func TestChannelAt_Stamps(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "milk")
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	stamp := bin + ".channel"

	// No stamp → unknown (pre-#508 installs, direct builds).
	if got := channelAt(bin); got != ChannelUnknown {
		t.Errorf("no stamp: channelAt = %q, want ChannelUnknown", got)
	}

	for _, ch := range []Channel{ChannelInstallSh, ChannelPyPI, ChannelNPM} {
		if err := os.WriteFile(stamp, []byte("channel: "+string(ch)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := channelAt(bin); got != ch {
			t.Errorf("stamp %q: channelAt = %q, want %q", ch, got, ch)
		}
	}

	for _, bad := range []string{
		"pypi",           // missing prefix
		"channel:",       // empty value
		"channel: brew",  // unrecognized channel
		"channel: pypi2", // near-miss must not parse
		"random noise\n", // garbage
	} {
		if err := os.WriteFile(stamp, []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := channelAt(bin); got != ChannelUnknown {
			t.Errorf("bad stamp %q: channelAt = %q, want ChannelUnknown", bad, got)
		}
	}

	// Whitespace tolerance: the installers write "channel: x\n".
	if err := os.WriteFile(stamp, []byte("  channel: npm  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := channelAt(bin); got != ChannelNPM {
		t.Errorf("padded stamp: channelAt = %q, want %q", got, ChannelNPM)
	}
}
