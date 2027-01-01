package main

// What makes the /config init wizard understand a service by name: matching a
// typed name ("mistral", "lm studio") to a known service, reusing a key that
// is already exported, offering the agents the config already has, and
// refusing text that is not an address.

import (
	"cmp"
	"context"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/config"
)

// initWizardConfiguredFn lists the agents already set up — a var so wizard
// tests are hermetic.
var initWizardConfiguredFn = initWizardConfigured

// initWizardConfigured returns the config's own agents as findings, the
// current primary first. An unreadable config offers nothing here: the commit
// reports that error.
func initWizardConfigured(cwd string) []initWizardFinding {
	cfg, err := config.LoadMergedIn(cwd)
	if err != nil {
		return nil
	}
	var found []initWizardFinding
	for _, a := range cfg.Agents {
		f := initWizardFinding{Name: a.Name, Label: a.Name, Provider: a.Provider, URL: a.URL,
			Model: a.Model, Detail: "already set up", Agent: &a, Escalation: cfg.EscalationAgent}
		if a.Model != "" {
			f.Detail += " · " + a.Model
		}
		if strings.EqualFold(a.Name, cfg.Agent) {
			f.Detail += " · current primary"
			found = append([]initWizardFinding{f}, found...)
			continue
		}
		found = append(found, f)
	}
	return found
}

// initWizardWithConfigured puts the configured agents ahead of what the scan
// found, dropping what one of them already covers (the model question lists
// everything a covered local server has).
func initWizardWithConfigured(configured, scanned []initWizardFinding) []initWizardFinding {
	found := append([]initWizardFinding(nil), configured...)
	for _, s := range scanned {
		covered := false
		for i := range found[:len(configured)] {
			c := &found[i]
			if s.Provider == cmp.Or(c.Provider, "local") && strings.TrimRight(s.URL, "/") == strings.TrimRight(c.URL, "/") {
				covered = true
				if s.Provider == "local" {
					c.Detail += " · " + s.Detail
				}
				break
			}
		}
		if !covered {
			found = append(found, s)
		}
	}
	return found
}

// initWizardNameKey folds case and punctuation: "LM Studio" = "lmstudio".
func initWizardNameKey(s string) string {
	return strings.NewReplacer(" ", "", ".", "", "-", "", "_", "").Replace(strings.ToLower(s))
}

// initWizardNamed resolves a typed service name: something already found
// first, then the known cloud services and local servers.
func initWizardNamed(st *initWizardState, answer string) (initWizardFinding, bool) {
	want := initWizardNameKey(answer)
	if want == "" {
		return initWizardFinding{}, false
	}
	for _, f := range st.found {
		if want == initWizardNameKey(f.Name) || want == initWizardNameKey(f.Label) {
			return f, true
		}
	}
	for _, k := range initWizardKeySources {
		if want == initWizardNameKey(k.Name) || want == initWizardNameKey(k.Label) {
			f := initWizardFinding{Name: k.Name, Label: k.Label, Provider: "bearer", URL: k.URL, Model: k.Model}
			if strings.TrimSpace(os.Getenv(k.Env)) != "" {
				f.KeyEnv = k.Env
			}
			return f, true
		}
	}
	for _, p := range initWizardURLPresets("local") {
		if want == initWizardNameKey(p.Name) {
			return initWizardFinding{Name: want, Label: p.Name, Provider: "local", URL: p.URL}, true
		}
	}
	return initWizardFinding{}, false
}

// initWizardTakeNamed applies a service typed by name at the provider or URL
// question. Those questions stay in the step count, unlike a pick from the
// opening list.
func initWizardTakeNamed(st *initWizardState, f initWizardFinding) string {
	out := initWizardTake(st, f)
	st.foundPicked = false
	if f.Provider == "local" && f.Agent == nil && len(f.Models) == 0 {
		out += initWizardProbe(st)
	}
	return out
}

// initWizardUseExportedKey wires the exported key of the service at the
// chosen URL, so a preset or a pasted address doesn't ask for a key the
// machine already has. Returns the note to show ("" = nothing to reuse).
func initWizardUseExportedKey(st *initWizardState) string {
	for _, k := range initWizardKeySources {
		if st.primary.Provider == "bearer" && st.primary.URL == k.URL && strings.TrimSpace(os.Getenv(k.Env)) != "" {
			return initWizardTakeNamed(st, initWizardFinding{Name: k.Name, Label: k.Label, Provider: "bearer",
				URL: k.URL, KeyEnv: k.Env, Model: k.Model})
		}
	}
	return ""
}

// initWizardValidURL reports whether s is an address milk can call.
func initWizardValidURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != ""
}

// initWizardHasCredential reports whether the primary can already
// authenticate. The api-key header (Azure) and token_cmd only count for a
// configured agent, before the credential question has been asked.
func initWizardHasCredential(st *initWizardState) bool {
	p := st.primary
	return p.APIKeyEnv != "" || p.APIKey != "" || p.TokenCmd != "" || p.Headers["api-key"] != ""
}

// initWizardKeepsEscalation reports whether the config already has an
// escalation agent, which the wizard then leaves alone. It still asks for a
// rebuild, which starts from nothing, and when that agent becomes the primary.
func initWizardKeepsEscalation(st *initWizardState) bool {
	if st.rebuild {
		return false
	}
	return slices.ContainsFunc(st.found, func(f initWizardFinding) bool {
		return f.Agent != nil && f.Escalation != "" && !strings.EqualFold(f.Escalation, st.primary.Name)
	})
}

// initWizardDefaultScope is where a blank answer saves: in the project only
// when it already has its own config, so a first setup works everywhere.
func initWizardDefaultScope(st *initWizardState) string {
	if p, err := config.LocalConfigPathIn(st.cwd); err == nil {
		if _, err := os.Stat(p); err == nil {
			return "local"
		}
	}
	return "global"
}

// initWizardAgentModelsFn lists the models the chosen service offers to this
// key — a var so wizard tests stay off the network.
var initWizardAgentModelsFn = func(ctx context.Context, ac config.AgentConfig, prefer string) ([]string, error) {
	return local.NewFromConfig(ac).ListModels(ctx, prefer)
}

// initWizardLoadModels fills the model question with what the service really
// offers, the suggested or current model first. Without a usable list the
// question stays a plain one; a rejected key is worth saying at once.
func initWizardLoadModels(st *initWizardState) string {
	p := st.primary
	st.allModels = nil
	if len(st.modelChoices) > 0 || p.URL == "" || (p.Provider != "local" && (p.Provider != "bearer" || !initWizardHasCredential(st))) {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	models, err := initWizardAgentModelsFn(ctx, p, st.modelDefault)
	if err != nil {
		if s := err.Error(); strings.Contains(s, "HTTP 401") || strings.Contains(s, "HTTP 403") {
			return yellow("  ! "+st.primary.Name+" rejected your key") + dim(" ("+s+") — check it before you go on") + "\n"
		}
		return ""
	}
	// The current model of a configured agent stays the default even when the
	// service doesn't list it; a mere suggestion doesn't.
	if p.Model != "" && !slices.Contains(models, p.Model) {
		models = append([]string{p.Model}, models...)
	}
	st.allModels = models
	st.modelChoices = models[:min(len(models), initWizardMaxListedModels)]
	return ""
}

// initWizardMaxListedModels keeps a huge catalog (OpenRouter has hundreds)
// from flooding the screen; typing part of a name searches all of it.
const initWizardMaxListedModels = 25

// initWizardSearchModels narrows the list by a typed part of a name. It
// returns the model to use, or narrowed = true when several match and the
// question must be asked again. Unknown text is kept as typed.
func initWizardSearchModels(st *initWizardState, answer string) (model string, narrowed bool) {
	if answer == "" || slices.Contains(st.allModels, answer) {
		return answer, false
	}
	var hits []string
	for _, m := range st.allModels {
		if strings.Contains(strings.ToLower(m), strings.ToLower(answer)) {
			hits = append(hits, m)
		}
	}
	switch len(hits) {
	case 0:
		return answer, false
	case 1:
		return hits[0], false
	}
	st.modelChoices = hits[:min(len(hits), initWizardMaxListedModels)]
	return "", true
}
