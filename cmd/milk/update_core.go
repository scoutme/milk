package main

// Host-independent self-update plumbing shared by milk's three surfaces: the
// TUI (/update), the CLI (milk update …) and ACP (/update over
// session/prompt). One check path — with the skipped-release filter and the
// last-check write-back — one install path, one notice wording. This is what
// makes the 24h debounce (config.ShouldCheckUpdate) actually hold across
// surfaces and a skipped release stop being announced everywhere at once.
//
// The TUI's bubbletea message plumbing (updateAvailableMsg, …) stays in
// repl.go; this file owns everything below it.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/updater"
)

// Install seams: tests stub these so /update install never resolves or
// replaces the running go-test binary. Production wires the real updater
// functions. checkLatest is the release-feed seam: tests stub it so the
// stamp logic can run without a network round trip.
var (
	updateBinaryPath = updater.CurrentBinaryPath
	updateApply      = updater.Apply
	checkLatest      = updater.CheckLatest
	// currentChannel reads how the running binary was installed (issue #508).
	// Seam so the routing tests don't need a stamp beside the go-test binary.
	currentChannel = updater.CurrentChannel
)

// bookkeepingPatch is updateCheck/skipUpdateRelease's disk write: a
// surgical re-read-single-key patch (config.PatchBookkeeping), never a
// snapshot of the in-memory struct — the 15s network call in between must
// not be able to stomp an edit made to the file meanwhile (#404's lost-
// update race). Indirection exists so tests can stub the disk write.
var bookkeepingPatch = config.PatchBookkeeping

// updateCheck fetches the newest applicable release and records the check.
// Compared to the raw updater call it applies milk's skip filter (a release
// the user chose to skip never comes back) and writes UpdateLastCheck after
// every successful check — up to date included, which is the whole point:
// without the write-back on the boring path, every surface would re-hit the
// release feed on every start while up to date and the shared 24h debounce
// would never hold. cfg is updated in memory; only the stamp key is patched
// to disk (see bookkeepingPatch).
func updateCheck(ctx context.Context, cfg *config.Config, dir string) (*updater.Release, error) {
	rel, err := checkLatest(ctx, version, cfg.UpdateCheckIncludePrerelease())
	if err != nil {
		return nil, err
	}
	cfg.UpdateLastCheck = time.Now().UTC().Format(time.RFC3339)
	_ = bookkeepingPatch(dir, map[string]string{"update_last_check": cfg.UpdateLastCheck})
	if rel != nil && rel.Tag == cfg.UpdateSkippedVersion {
		return nil, nil
	}
	return rel, nil
}

// updateInstall downloads rel over the running binary. Callers gate the
// install channel first (updateChannelGate, issue #508): the guard lives at
// the surfaces so the refusal prints before any "installing…" line.
// On Windows the
// running binary is replaced by renaming it aside (the process keeps the old
// image until it exits, so callers must tell the user to restart milk itself
// — a new session would NOT pick the new version up). If the rename is denied
// the download is staged for the next start: the returned error wraps
// updater.ErrWindowsStaged, which callers must surface as a deferred success
// ("applied on next start"), never as a failure. The same restart rule holds
// for ErrWindowsManual's genuinely-failed path, where the error wraps
// updater.ErrWindowsManual with the temp path appended and callers must
// surface it and never claim success.
func updateInstall(ctx context.Context, rel *updater.Release, progress func(done, total int64)) error {
	dest, err := updateBinaryPath()
	if err != nil {
		return fmt.Errorf("resolving binary path: %w", err)
	}
	return updateApply(ctx, rel, dest, progress)
}

// skipUpdateRelease records tag as the skipped release in config. The skip
// is honored by every check path afterwards (updateCheck's filter) until a
// newer release appears.
func skipUpdateRelease(cfg *config.Config, tag string, dir string) {
	cfg.UpdateSkippedVersion = tag
	_ = bookkeepingPatch(dir, map[string]string{"update_skipped_version": tag})
}

// updateAvailableNotice is the out-of-band "new release" line, used by the
// ACP channel's startup announcement (the TUI shows its status-bar hint
// instead). Actionable because it is only ever sent after a completed check.
func updateAvailableNotice(rel *updater.Release) string {
	return fmt.Sprintf("%s %s available — /update install (or /update skip)", milkTag(), rel.Tag)
}

// parseUpdateSub splits a /update argument line into its verb and the force
// flag (issue #508). Accepted shapes: "", <verb>, "install force", and the
// bare "force" shorthand for "install force"; anything else reports ok=false
// so the caller prints the usage line.
func parseUpdateSub(sub string) (verb string, force, ok bool) {
	fields := strings.Fields(sub)
	switch {
	case len(fields) == 0:
		return "", false, true
	case len(fields) == 1 && fields[0] == "force":
		return "install", true, true
	case len(fields) == 1:
		return fields[0], false, true
	case len(fields) == 2 && fields[0] == "install" && fields[1] == "force":
		return "install", true, true
	}
	return "", false, false
}

// updateChannelGate decides whether an in-place update may proceed for the
// running binary's install channel (issue #508). Package-managed binaries
// (pip, npm stamps) are owned by their manager: an in-place replace would be
// silently reverted by the manager's next install, so without force it
// returns a refusal that routes to the manager's own update command; with
// force it returns a warning to show alongside the forced install.
// install.sh installs and unstamped binaries (direct builds, pre-#508
// installs) return "" — in-place replace is the designed behavior there.
// forceSyntax names the surface's force option ("/update install force" for
// the slash surfaces, "milk update install --force" for the CLI).
func updateChannelGate(force bool, forceSyntax string) (refusal, warning string) {
	switch currentChannel() {
	case updater.ChannelPyPI:
		if !force {
			return fmt.Sprintf("installed via pip — run `pip install -U milkai` to update; to replace the binary in place anyway use %s (your package manager may revert it)", forceSyntax), ""
		}
		return "", "installed via pip — replacing the binary in place anyway; `pip install -U milkai` will revert it on the next install"
	case updater.ChannelNPM:
		if !force {
			return fmt.Sprintf("installed via npm — run `npm install -g milkai@latest` to update; to replace the binary in place anyway use %s (your package manager may revert it)", forceSyntax), ""
		}
		return "", "installed via npm — replacing the binary in place anyway; `npm install -g milkai@latest` will revert it on the next install"
	}
	return "", ""
}
