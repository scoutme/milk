package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The files panel has rendered the title "files" since it shipped while its
// command stayed /panel project (the region's birth name). The canonical
// user-facing name is now "files" everywhere — with "project" accepted as a
// legacy alias so muscle memory, docs links and old state files keep working.

func TestPanelName_FilesCanonical_ProjectAlias(t *testing.T) {
	if got := panelSubName(regionProject); got != "files" {
		t.Errorf("panelSubName(regionProject) = %q, want files", got)
	}
	for _, sub := range []string{"files", "project"} {
		if got := regionForPanelSub(sub); got != regionProject {
			t.Errorf("regionForPanelSub(%q) = %v, want regionProject", sub, got)
		}
		if got := panelRegionForSubName(sub); got != regionProject {
			t.Errorf("panelRegionForSubName(%q) = %v, want regionProject", sub, got)
		}
	}

	// Both literals toggle the panel, and both toast the canonical command.
	for _, sub := range []string{"files", "project"} {
		m := dragTestModel()
		m.panelProject = false
		updated, _ := m.handlePanelCmd(sub)
		mm := updated.(model)
		if !mm.panelProject {
			t.Errorf("/panel %s did not open the files panel", sub)
		}
		found := false
		for _, ev := range mm.toastHistory {
			if strings.Contains(ev.text, "files panel: on") && ev.hint == "/panel files" {
				found = true
			}
		}
		if !found {
			t.Errorf("/panel %s must toast the canonical name (files panel: on / /panel files)", sub)
		}
	}
}

func TestLoadPanelState_LegacyProjectKey(t *testing.T) {
	// Pre-rename state files key the files panel "project" — they must keep
	// restoring.
	dir := t.TempDir()
	path := filepath.Join(dir, "panel-state-x.json")
	raw := map[string]any{
		"version": panelStateFileVersion,
		"panels":  map[string]bool{"project": true, "git": true},
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	m := dragTestModel()
	m.loadPanelState(path)
	if !m.panelProject {
		t.Error("legacy \"project\" state key must restore the files panel")
	}
	if !m.panelGit {
		t.Error("git key must still restore")
	}
}
