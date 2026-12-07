package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// Command builds the "eval" command tree: run scenarios against agent
// adapters, judge results, and generate comparison reports. Mounted as a
// subcommand of the main milk CLI (`milk eval ...`).
func Command() *cobra.Command {
	var listAdapters bool

	root := &cobra.Command{
		Use:   "eval",
		Short: "Agent evaluation harness for milk",
		Long:  "Run scenarios against agent adapters, judge results, and generate comparison reports.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if listAdapters {
				names := List()
				if len(names) == 0 {
					fmt.Println("No adapters registered.")
					return nil
				}
				fmt.Println("Available adapters:")
				for _, n := range names {
					fmt.Printf("  %s\n", n)
				}
				fmt.Printf("\nUsage: milk eval run --agents %s\n", strings.Join(names, ","))
				fmt.Println("With args: milk eval run --agents \"milk-tui[--agent,mimo-local]\"")
				return nil
			}
			return cmd.Help()
		},
	}

	root.Flags().BoolVar(&listAdapters, "list", false, "List available agent adapters")

	root.AddCommand(evalRunCmd())
	root.AddCommand(evalJudgeCmd())
	root.AddCommand(evalReportCmd())

	return root
}

// ---------------------------------------------------------------------------
// run subcommand
// ---------------------------------------------------------------------------

func evalRunCmd() *cobra.Command {
	var (
		scenarioDir string
		agents      string
		category    string
		multiTurn   bool
		resultsDir  string
		judgeAgent  string
		repetitions int
		experiment  string
		isolate     string
	)

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run scenarios against agent adapters",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()

			// --results defaults outside the source tree (<milk state root>/
			// eval/results); resolved here, not at flag registration, so
			// --config-root/$MILK_CONFIG_ROOT is already applied.
			if !cmd.Flags().Changed("results") {
				resultsDir = DefaultResultsDir()
			}

			// The experiment file defines the full suite (adapters,
			// scenarios, repetitions, judge, sandbox, budgets); explicitly
			// set CLI flags override its fields one by one.
			var exp *Experiment
			if experiment != "" {
				loaded, err := LoadExperiment(experiment)
				if err != nil {
					return err
				}
				exp = loaded
				if cmd.Flags().Changed("agents") {
					exp.Agents = parseCommaList(agents)
				}
				if cmd.Flags().Changed("scenarios") {
					exp.Scenarios = scenarioDir
				}
				if cmd.Flags().Changed("category") {
					exp.Select.Category = category
				}
				if cmd.Flags().Changed("multi-turn") {
					exp.Select.MultiTurn = multiTurn
				}
				if cmd.Flags().Changed("judge-agent") {
					exp.JudgeAgent = judgeAgent
				}
				if cmd.Flags().Changed("results") {
					exp.Results = resultsDir
				}
				if cmd.Flags().Changed("repetitions") {
					exp.Repetitions = repetitions
				}
				if cmd.Flags().Changed("isolate") {
					exp.Isolate = isolate
				}
			}

			// Parse agent names. With an experiment, the specs are the
			// experiment's agents plus one labeled milk-tui adapter per
			// versions entry (git refs built on demand) — the version
			// matrix compares milk binaries side by side in one run.
			agentSpecs := parseCommaList(agents)
			judge := judgeAgent
			if exp != nil {
				resolved, rerr := exp.ResolveAdapterSpecs()
				if rerr != nil {
					return rerr
				}
				agentSpecs = resolved
				judge = exp.JudgeAgent
			}
			if len(agentSpecs) == 0 {
				agentSpecs = List()
			}
			if len(agentSpecs) == 0 {
				return fmt.Errorf("no adapters registered; import adapter packages for side effects")
			}

			// Create harness.
			h, err := NewHarness(agentSpecs, judge)
			if err != nil {
				return fmt.Errorf("creating harness: %w", err)
			}

			// Run scenarios.
			var results []ScenarioResult
			if exp != nil {
				results, err = h.RunExperiment(ctx, exp)
			} else {
				h.Repetitions = repetitions
				h.Isolation = IsolationConfig{Mode: isolate}
				results, err = h.RunAll(ctx, scenarioDir, agentSpecs, category, multiTurn)
			}
			if err != nil {
				return fmt.Errorf("running scenarios: %w", err)
			}

			// Write results.
			outDir := resultsDir
			if exp != nil {
				outDir = exp.Results
			}
			if err := writeResults(outDir, results); err != nil {
				return fmt.Errorf("writing results: %w", err)
			}

			// Print summary report to stdout.
			report := GenerateReport(results)
			fmt.Println(report)

			return nil
		},
	}

	cmd.Flags().StringVar(&scenarioDir, "scenarios", "eval/scenarios", "directory of scenario YAML files")
	cmd.Flags().StringVar(&agents, "agents", "", "comma-separated adapter names (default: all registered)")
	cmd.Flags().StringVar(&category, "category", "", "filter by category name")
	cmd.Flags().BoolVar(&multiTurn, "multi-turn", false, "only run multi-turn scenarios")
	cmd.Flags().StringVar(&resultsDir, "results", DefaultResultsDir(), "output directory for results (default: <milk state root>/eval/results)")
	cmd.Flags().StringVar(&judgeAgent, "judge-agent", "", "agent name from ~/.milk/config.json to use as the LLM judge (default: primary agent)")
	cmd.Flags().IntVar(&repetitions, "repetitions", 1, "run every scenario N times, fully isolated (fresh workdir, fresh sandbox) — for nth-run variance")
	cmd.Flags().StringVar(&experiment, "experiment", "", "experiment YAML file defining the full suite (adapters, scenarios, repetitions, judge, sandbox, budgets); explicit flags override its fields")
	cmd.Flags().StringVar(&isolate, "isolate", "", "filesystem isolation for agent runs: auto|bwrap|off (bubblewrap; workdir + state roots writable, everything else read-only — issue #355; empty = the experiment's isolate: field)")

	return cmd
}

// ---------------------------------------------------------------------------
// judge subcommand
// ---------------------------------------------------------------------------

func evalJudgeCmd() *cobra.Command {
	var (
		resultsDir  string
		scenarioDir string
		judgeAgent  string
	)

	cmd := &cobra.Command{
		Use:   "judge",
		Short: "Re-score existing results against scenario rubrics",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()

			if !cmd.Flags().Changed("results") {
				resultsDir = DefaultResultsDir()
			}

			// Load scenarios for rubric lookup.
			scenarios, err := LoadScenarios(scenarioDir)
			if err != nil {
				return fmt.Errorf("loading scenarios: %w", err)
			}
			scenarioMap := make(map[string]Scenario, len(scenarios))
			for _, s := range scenarios {
				scenarioMap[s.Name] = s
			}

			// Load existing results.
			results, err := loadResults(resultsDir)
			if err != nil {
				return fmt.Errorf("loading results: %w", err)
			}

			// Create judge.
			judge, err := NewJudgeFromConfig(judgeAgent)
			if err != nil {
				return fmt.Errorf("creating judge: %w", err)
			}

			// Re-score each scenario result.
			progress := newProgressReporter(os.Stderr)
			defer progress.Stop()
			for i, sr := range results {
				scenario, ok := scenarioMap[sr.ScenarioName]
				if !ok {
					progress.Logf("warning: scenario %q not found in %s, skipping", sr.ScenarioName, scenarioDir)
					continue
				}

				for agentName, ar := range sr.AgentResults {
					progress.Setf("%s/%s: judging %d turn(s)", sr.ScenarioName, agentName, len(ar.RunResults))
					scores, missing, err := judge.Score(ctx, scenario, ar.RunResults)
					if err != nil {
						progress.Logf("warning: scoring %s/%s: %v", sr.ScenarioName, agentName, err)
						continue
					}
					ar.Scores = scores
					ar.MissingCriteria = missing
					// Multi-turn scenarios carry their rubric per turn; the top-level
					// Rubric is empty for them, so scoring against it alone gives 0.
					rubric := scenarioRubric(scenario)
					ar.WeightedScore = WeightedScore(scores, rubric)
					ar.NormalizedScore = NormalizedScore(scores, rubric)
					// A successful re-score replaces the previous judgment wholesale:
					// clear any stale JudgeError so re-judging after a judge fix does
					// not keep rendering ERR for a now-healthy score.
					ar.JudgeError = ""
					ar.Judged = true
					sr.AgentResults[agentName] = ar
				}
				results[i] = sr
			}

			// Write updated results.
			if err := writeResults(resultsDir, results); err != nil {
				return fmt.Errorf("writing re-scored results: %w", err)
			}

			// Print report.
			report := GenerateReport(results)
			fmt.Println(report)

			return nil
		},
	}

	cmd.Flags().StringVar(&resultsDir, "results", DefaultResultsDir(), "results directory from a prior run")
	cmd.Flags().StringVar(&scenarioDir, "scenarios", "eval/scenarios", "scenario files directory for rubric lookup")
	cmd.Flags().StringVar(&judgeAgent, "judge-agent", "", "agent name from ~/.milk/config.json to use as the LLM judge (default: primary agent)")

	return cmd
}

// ---------------------------------------------------------------------------
// report subcommand
// ---------------------------------------------------------------------------

func evalReportCmd() *cobra.Command {
	var (
		resultsDir string
		outputFile string
		cacheOnly  bool
		jsonFmt    bool
		htmlFmt    bool
	)

	cmd := &cobra.Command{
		Use:   "report",
		Short: "Generate a comparison report from existing results",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("results") {
				resultsDir = DefaultResultsDir()
			}

			// Load results.
			results, err := loadResults(resultsDir)
			if err != nil {
				return fmt.Errorf("loading results: %w", err)
			}

			var report string
			switch {
			case htmlFmt:
				report = GenerateHTML(results)
			case jsonFmt:
				data := GenerateJSON(results)
				report = string(data)
			case cacheOnly:
				report = GenerateCacheReport(results)
			default:
				report = GenerateReport(results)
			}

			// Write output. HTML defaults into the results directory (a report is
			// a file to open and share, not a stream to pipe); every other format
			// keeps its stdout/-o behavior.
			switch {
			case htmlFmt && outputFile == "":
				path := filepath.Join(resultsDir, "report.html")
				if err := os.MkdirAll(resultsDir, 0o755); err != nil {
					return fmt.Errorf("creating results dir: %w", err)
				}
				if err := os.WriteFile(path, []byte(report), 0644); err != nil {
					return fmt.Errorf("writing report: %w", err)
				}
				fmt.Fprintf(os.Stderr, "Report written to %s\n", path)
			case outputFile != "":
				if err := os.WriteFile(outputFile, []byte(report), 0644); err != nil {
					return fmt.Errorf("writing report: %w", err)
				}
				fmt.Fprintf(os.Stderr, "Report written to %s\n", outputFile)
			default:
				fmt.Print(report)
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&resultsDir, "results", DefaultResultsDir(), "results directory")
	cmd.Flags().StringVarP(&outputFile, "output", "o", "", "output file (default: stdout)")
	cmd.Flags().BoolVar(&cacheOnly, "cache-only", false, "only show cache analysis")
	cmd.Flags().BoolVar(&jsonFmt, "json", false, "output in JSON format")
	cmd.Flags().BoolVar(&htmlFmt, "html", false, "output a self-contained HTML report (default: write <results>/report.html)")

	return cmd
}

// ---------------------------------------------------------------------------
// Result persistence
// ---------------------------------------------------------------------------

// writeResults persists ScenarioResults as JSON. Each scenario gets its own
// directory with a result file per agent.
func writeResults(dir string, results []ScenarioResult) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("creating results dir: %w", err)
	}

	// Normalize the explicit judged marker on every write (issue #479): each
	// cell's `judged` field is derived through judged(), so re-scored legacy
	// files and any path that forgot to set the field still persist a correct
	// value for external consumers.
	for i := range results {
		for name, ar := range results[i].AgentResults {
			if j := ar.judged(); j != ar.Judged {
				ar.Judged = j
				results[i].AgentResults[name] = ar
			}
		}
	}

	// Write aggregated results file.
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return fmt.Errorf("marshalling results: %w", err)
	}
	resultsFile := dir + "/results.json"
	// Preserve a previous run's results instead of silently overwriting them:
	// re-running the same experiment must never destroy the earlier dataset.
	// The reports keep reading results.json; older runs land next to it.
	if prev, err := os.ReadFile(resultsFile); err == nil {
		base := dir + "/results." + time.Now().Format("20060102-150405")
		bak := base + ".json"
		for n := 2; ; n++ {
			if _, err := os.Stat(bak); err != nil {
				break
			}
			bak = fmt.Sprintf("%s-%d.json", base, n)
		}
		_ = os.WriteFile(bak, prev, 0644)
	}
	if err := os.WriteFile(resultsFile, data, 0644); err != nil {
		return fmt.Errorf("writing %s: %w", resultsFile, err)
	}

	return nil
}

// loadResults reads ScenarioResults from a results directory.
func loadResults(dir string) ([]ScenarioResult, error) {
	resultsFile := dir + "/results.json"
	data, err := os.ReadFile(resultsFile)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", resultsFile, err)
	}

	var results []ScenarioResult
	if err := json.Unmarshal(data, &results); err != nil {
		return nil, fmt.Errorf("parsing results JSON: %w", err)
	}

	return results, nil
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// parseCommaList splits a comma-separated string into trimmed, non-empty
// tokens, treating "[...]" adapter-arg brackets as atomic — a comma inside
// brackets (e.g. "claude-code[--cache-cooldown,5m]") does not split the token.
func parseCommaList(s string) []string {
	if s == "" {
		return nil
	}
	var result []string
	depth := 0
	start := 0
	flush := func(end int) {
		if tok := strings.TrimSpace(s[start:end]); tok != "" {
			result = append(result, tok)
		}
	}
	for i, r := range s {
		switch r {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				flush(i)
				start = i + 1
			}
		}
	}
	flush(len(s))
	return result
}
