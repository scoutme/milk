package showcase

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// replay_session must survive the yaml round-trip the derive command uses to
// persist a manifest — the recorder reads it back to launch with --replay.
func TestManifest_ReplaySessionRoundTrip(t *testing.T) {
	m := &Manifest{Name: "derived-x", ReplaySession: "abc123", Launch: "--new"}
	out, err := MarshalDerive(m)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(out), "replay_session: abc123") {
		t.Errorf("marshalled manifest lacks replay_session:\n%s", out)
	}
	var back Manifest
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.ReplaySession != "abc123" {
		t.Errorf("round-trip ReplaySession = %q, want abc123", back.ReplaySession)
	}
}

// An absent replay_session must marshal away (omitempty): live manifests are
// byte-identical to before the field existed.
func TestManifest_ReplaySessionOmitted(t *testing.T) {
	out, err := MarshalDerive(&Manifest{Name: "live", Launch: "--new"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(out), "replay_session") {
		t.Errorf("live manifest must not carry replay_session:\n%s", out)
	}
}
