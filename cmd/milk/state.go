package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/scoutme/milk/internal/state"
)

// stateCmd is the `milk state` command group: export and import the memory and
// session store as a portable bundle (issue #599, ADR-0117). The bundle is the
// tier-1 transport for moving milk state between machines; live sharing/sync is
// a deferred tier-2 that will reuse this format as its wire shape.
var stateCmd = &cobra.Command{
	Use:   "state",
	Short: "Export and import milk's memory and session state",
	Long: `Export and import milk's memory (percepts) and session store as a portable,
versioned bundle. The bundle mirrors the state-root layout and is verified with
a SHA-256 per member on import.

  milk state export backup.tar.gz            # memory + sessions (config excluded)
  milk state export backup.tar.gz --include-config
  milk state import backup.tar.gz --dry-run  # preview the merge plan
  milk state import backup.tar.gz            # merge (never clobbers without --force)

Import merges rather than overwrites: sessions are copied by UUID, the session
index is regenerated from the sessions' cwd fields, percepts are merged by ID,
and the global memory archive is appended. The config file is only written when
--import-config is passed, because it can hold API keys.`,
}

var (
	stateExportOut           string
	stateExportIncludeConfig bool
	stateExportJSON          bool
)

var stateExportCmd = &cobra.Command{
	Use:   "export [dest.tar.gz]",
	Short: "Write memory + sessions to a portable bundle",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		dest := stateExportOut
		if len(args) > 0 {
			dest = args[0]
		}
		if strings.TrimSpace(dest) == "" {
			return fmt.Errorf("no destination: pass a path argument or --out")
		}
		res, err := state.Export(state.ExportOptions{
			DestPath:      dest,
			IncludeConfig: stateExportIncludeConfig,
			MilkVersion:   version,
		})
		if err != nil {
			return err
		}
		return formatExportSummary(cmd.OutOrStdout(), res, stateExportJSON)
	},
}

var (
	stateImportDryRun     bool
	stateImportForce      bool
	stateImportConfig     bool
	stateImportRemap      []string
	stateImportJSON       bool
)

var stateImportCmd = &cobra.Command{
	Use:   "import <bundle.tar.gz>",
	Short: "Merge a state bundle into this machine",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		remap, err := parseRemapCWD(stateImportRemap)
		if err != nil {
			return err
		}
		res, err := state.Import(state.ImportOptions{
			BundlePath:   args[0],
			DryRun:       stateImportDryRun,
			Force:        stateImportForce,
			RemapCWD:     remap,
			ImportConfig: stateImportConfig,
		})
		if err != nil {
			return err
		}
		return formatImportSummary(cmd.OutOrStdout(), res, stateImportJSON)
	},
}

// parseRemapCWD turns repeated --remap-cwd old=new pairs into a map. It rejects
// a pair without exactly one '=' and an empty old path.
func parseRemapCWD(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		old, new, found := strings.Cut(p, "=")
		if !found || strings.TrimSpace(old) == "" || strings.TrimSpace(new) == "" {
			return nil, fmt.Errorf("invalid --remap-cwd %q: want old=new with both sides non-empty", p)
		}
		out[old] = new
	}
	return out, nil
}

func init() {
	stateExportCmd.Flags().StringVar(&stateExportOut, "out", "", "Destination bundle path (same as the positional argument)")
	stateExportCmd.Flags().BoolVar(&stateExportIncludeConfig, "include-config", false, "Include config.json in the bundle (it can hold API keys)")
	stateExportCmd.Flags().BoolVar(&stateExportJSON, "json", false, "Emit the result as JSON")

	stateImportCmd.Flags().BoolVar(&stateImportDryRun, "dry-run", false, "Report the merge plan without writing anything")
	stateImportCmd.Flags().BoolVar(&stateImportForce, "force", false, "Overwrite existing session files and percept stores")
	stateImportCmd.Flags().BoolVar(&stateImportConfig, "import-config", false, "Write config.json from the bundle (it can hold API keys)")
	stateImportCmd.Flags().StringArrayVar(&stateImportRemap, "remap-cwd", nil, "Rewrite a session cwd from one path to another (repeatable: old=new)")
	stateImportCmd.Flags().BoolVar(&stateImportJSON, "json", false, "Emit the result as JSON")

	stateCmd.AddCommand(stateExportCmd)
	stateCmd.AddCommand(stateImportCmd)
	rootCmd.AddCommand(stateCmd)
}

// formatExportSummary renders the export result, as JSON or as a short
// human-readable block. Split out from the cobra RunE so it is unit-testable.
func formatExportSummary(w io.Writer, res state.ExportResult, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(res)
	}
	c := res.Manifest.Counts
	fmt.Fprintf(w, "Exported %d session(s), %d memory file(s), %d sidecar(s)", c.Sessions, c.MemoryFiles, c.Sidecars)
	if c.ArchiveLines > 0 {
		fmt.Fprintf(w, ", %d archive line(s)", c.ArchiveLines)
	}
	if c.Config {
		fmt.Fprint(w, ", config.json")
	}
	fmt.Fprintf(w, " → %s\n", res.Path)
	fmt.Fprintf(w, "  bundle v%d, %d member(s) verified by SHA-256\n", res.Manifest.BundleVersion, len(res.Manifest.Files))
	return nil
}

// formatImportSummary renders the import result, as JSON or as a short
// human-readable block, including any warnings (skipped sessions, config not
// imported, …). Split out from the cobra RunE so it is unit-testable.
func formatImportSummary(w io.Writer, res state.ImportResult, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(w).Encode(res)
	}
	verb := "Imported"
	if res.DryRun {
		verb = "Would import"
	}
	fmt.Fprintf(w, "%s %d session(s) (+%d overwrite, %d skipped), %d sidecar(s)\n",
		verb, res.SessionsAdded, res.SessionsOverwrite, res.SessionsSkipped, res.SidecarsWritten)
	fmt.Fprintf(w, "  memory: +%d percept(s), %d merged, %d skipped, %d archive line(s) appended\n",
		res.PerceptsAdded, res.PerceptsMerged, res.PerceptsSkipped, res.ArchiveAppended)
	if res.ConfigImported {
		fmt.Fprint(w, "  config.json imported\n")
	}
	for _, warn := range res.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", warn)
	}
	return nil
}