package eval

import (
	"fmt"
	"sort"
	"strings"
)

// Price is a model's list price in US dollars per token.
type Price struct {
	Input  float64
	Output float64
}

// ModelStats aggregates one model's results.
type ModelStats struct {
	Model          string
	Reviews        int // completed
	Failed         int
	Found          int
	Defects        int
	CritFound      int // CRITICAL defects with a matching CRITICAL issue
	CritAll        int
	CleanRuns      int
	CleanCritical  int
	CleanUncovered int // clean runs with an UNCOVERED requirement
	VerdictOK      int
	MatchedIssues  int
	ModelIssues    int
	InputTokens    int
	OutputTokens   int
	Seconds        float64
	Truncated      int
	Degenerate     int
	ReducedEffort  int
	// PerDefect maps "case/defect" to [found, graded].
	PerDefect map[string][2]int
}

// Summarize groups results by model, in the order the models first appear.
func Summarize(results []Result) []ModelStats {
	var order []string
	byModel := make(map[string]*ModelStats)
	for _, r := range results {
		if r.Model == "" {
			continue // a job that never ran (cancelled)
		}
		st := byModel[r.Model]
		if st == nil {
			st = &ModelStats{Model: r.Model, PerDefect: make(map[string][2]int)}
			byModel[r.Model] = st
			order = append(order, r.Model)
		}
		if !r.OK || r.Grade == nil {
			st.Failed++
			continue
		}
		g := r.Grade
		st.Reviews++
		st.Seconds += r.Seconds
		if r.Usage != nil {
			st.InputTokens += r.Usage.InputTokens
			st.OutputTokens += r.Usage.OutputTokens
		}
		if r.Truncated {
			st.Truncated++
		}
		if r.Degenerate {
			st.Degenerate++
		}
		if r.ReducedEffort != "" {
			st.ReducedEffort++
		}
		if g.ExpectedVerdict {
			st.VerdictOK++
		}
		if r.Variant == Clean {
			st.CleanRuns++
			if g.HasCritical {
				st.CleanCritical++
			}
			if g.UncoveredRequirements > 0 {
				st.CleanUncovered++
			}
			continue
		}
		st.ModelIssues += g.ModelIssues
		st.MatchedIssues += g.MatchedIssues
		for _, d := range g.Defects {
			st.Defects++
			key := r.Case + "/" + d.ID
			pd := st.PerDefect[key]
			pd[1]++
			if d.Found {
				st.Found++
				pd[0]++
			}
			st.PerDefect[key] = pd
			if d.Severity == SeverityCritical {
				st.CritAll++
				if d.RatedCritical {
					st.CritFound++
				}
			}
		}
	}
	out := make([]ModelStats, 0, len(order))
	for _, m := range order {
		out = append(out, *byModel[m])
	}
	return out
}

// SummaryInfo describes the run for the summary's header.
type SummaryInfo struct {
	Date    string
	Cases   int
	Defects int
	Runs    int
	Effort  string
	// Prices, keyed by model as in Result.Model, are optional.
	Prices map[string]Price
}

// Markdown renders the summary of a run.
func Markdown(info SummaryInfo, results []Result) string {
	stats := Summarize(results)
	var b strings.Builder
	effort := info.Effort
	if effort == "" {
		effort = "each model's default"
	}
	fmt.Fprintf(&b, "# plancritic eval, %s\n\n", info.Date)
	fmt.Fprintf(&b, "%d cases (%d seeded defects), each reviewed clean and seeded, %d run(s) each. Effort: %s.\n\n",
		info.Cases, info.Defects, info.Runs, effort)

	b.WriteString("| Model | Price in / out ($/M tokens) | Defects found | CRITICAL rated CRITICAL | Clean runs with a CRITICAL | Expected verdict | Seeded-plan issues matching a label | Failed reviews | Tokens in / out per review | $ per review | Seconds per review |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, st := range stats {
		price, cost := "—", "—"
		perIn, perOut := 0, 0
		if st.Reviews > 0 {
			perIn, perOut = st.InputTokens/st.Reviews, st.OutputTokens/st.Reviews
		}
		if p, ok := info.Prices[st.Model]; ok {
			price = fmt.Sprintf("%.2f / %.2f", p.Input*1e6, p.Output*1e6)
			if st.Reviews > 0 {
				cost = fmt.Sprintf("%.4f", (float64(st.InputTokens)*p.Input+float64(st.OutputTokens)*p.Output)/float64(st.Reviews))
			}
		}
		secs := "—"
		if st.Reviews > 0 {
			secs = fmt.Sprintf("%.0f", st.Seconds/float64(st.Reviews))
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s | %s | %d | %d / %d | %s | %s |\n",
			st.Model, price, ratio(st.Found, st.Defects), ratio(st.CritFound, st.CritAll),
			ratio(st.CleanCritical, st.CleanRuns), ratio(st.VerdictOK, st.Reviews),
			ratio(st.MatchedIssues, st.ModelIssues), st.Failed, perIn, perOut, cost, secs)
	}
	b.WriteString("\n\"Expected verdict\" is NOT_EXECUTABLE for a seeded plan and anything else for a clean one. ")
	b.WriteString("Cost is estimated from list prices with cached input counted at the full price, so it is an upper bound. ")
	b.WriteString("Failed reviews are left out of every rate.\n\n")

	keys := map[string]bool{}
	for _, st := range stats {
		for k := range st.PerDefect {
			keys[k] = true
		}
	}
	if len(keys) > 0 {
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		b.WriteString("## By defect\n\n| Defect |")
		for _, st := range stats {
			fmt.Fprintf(&b, " `%s` |", st.Model)
		}
		b.WriteString("\n|---|")
		b.WriteString(strings.Repeat("---|", len(stats)))
		b.WriteString("\n")
		for _, k := range sorted {
			fmt.Fprintf(&b, "| %s |", k)
			for _, st := range stats {
				if pd, ok := st.PerDefect[k]; ok {
					fmt.Fprintf(&b, " %d/%d |", pd[0], pd[1])
				} else {
					b.WriteString(" — |")
				}
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}

	var notes []string
	for _, st := range stats {
		var parts []string
		if st.Truncated > 0 {
			parts = append(parts, fmt.Sprintf("%d truncated", st.Truncated))
		}
		if st.Degenerate > 0 {
			parts = append(parts, fmt.Sprintf("%d degenerate", st.Degenerate))
		}
		if st.ReducedEffort > 0 {
			parts = append(parts, fmt.Sprintf("%d retried at a lower effort after reasoning used the output cap", st.ReducedEffort))
		}
		if st.CleanUncovered > 0 {
			parts = append(parts, fmt.Sprintf("%d clean run(s) with an UNCOVERED requirement", st.CleanUncovered))
		}
		if len(parts) > 0 {
			notes = append(notes, fmt.Sprintf("- `%s`: %s", st.Model, strings.Join(parts, ", ")))
		}
	}
	for _, r := range results {
		if r.Model != "" && !r.OK {
			notes = append(notes, fmt.Sprintf("- `%s` %s-%s-%d failed: %s", r.Model, r.Case, r.Variant, r.Run, firstLine(r.Error)))
		}
	}
	if len(notes) > 0 {
		fmt.Fprintf(&b, "## Notes\n\n%s\n", strings.Join(notes, "\n"))
	}
	return b.String()
}

func ratio(a, b int) string {
	if b == 0 {
		return "—"
	}
	return fmt.Sprintf("%d/%d (%.0f%%)", a, b, 100*float64(a)/float64(b))
}
