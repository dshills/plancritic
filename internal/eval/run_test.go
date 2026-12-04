package eval

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dshills/plancritic/internal/review"
	"github.com/dshills/plancritic/pkg/plancritic"
)

func TestParseModel(t *testing.T) {
	tests := []struct {
		in, provider, model, str string
	}{
		{"openai:gpt-6.1-sol", "openai", "gpt-6.1-sol", "gpt-6.1-sol"},
		{"claude-opus-5-5", "anthropic", "claude-opus-5-5", "claude-opus-5-5"},
		{"z-ai/glm-5.3-flash", "openrouter", "z-ai/glm-5.3-flash", "z-ai/glm-5.3-flash"},
		{"openrouter:openai/gpt-6.1-sol", "openrouter", "openai/gpt-6.1-sol", "openai/gpt-6.1-sol"},
		{"openrouter:deepseek/deepseek-v4.1-flash:nitro", "openrouter", "deepseek/deepseek-v4.1-flash:nitro", "deepseek/deepseek-v4.1-flash:nitro"},
		{"anthropic:my-alias", "anthropic", "my-alias", "anthropic:my-alias"},
	}
	for _, tt := range tests {
		m, err := ParseModel(tt.in)
		if err != nil || m.Provider != tt.provider || m.Model != tt.model || m.String() != tt.str {
			t.Errorf("ParseModel(%q) = %+v %q, %v", tt.in, m, m.String(), err)
		}
	}
	for _, bad := range []string{"mystery-model", "openai:", ""} {
		if _, err := ParseModel(bad); err == nil {
			t.Errorf("ParseModel(%q) should fail", bad)
		}
	}
	if s := (ModelSpec{Provider: "openrouter", Model: "a/b:c"}).Slug(); s != "a__b_c" {
		t.Errorf("slug = %q", s)
	}
}

func TestRunGradesAndRecords(t *testing.T) {
	cases, err := LoadCorpus("../../eval/corpus")
	if err != nil {
		t.Fatal(err)
	}
	cases = cases[:1]
	out := t.TempDir()
	var calls atomic.Int32
	// The fake model finds the first seeded defect, raises one false
	// CRITICAL on a clean plan's first run, and fails one seeded run.
	check := func(_ context.Context, o plancritic.CheckOptions) (*plancritic.CheckResult, error) {
		n := calls.Add(1)
		if o.ProfileName != cases[0].Profile || !o.NoResultCache || o.SpecPath == "" || o.Model != "z-ai/glm-5.3-flash" || o.ProviderName != "openrouter" {
			t.Errorf("unexpected options: %+v", o)
		}
		plan, err := os.ReadFile(o.PlanPath)
		if err != nil {
			return nil, err
		}
		rev := &review.Review{Summary: review.Summary{Verdict: review.VerdictWithClarifications}, Meta: review.Meta{Usage: &review.Usage{Calls: 1, InputTokens: 1000, OutputTokens: 200}}}
		d := cases[0].Defects[0]
		switch {
		case string(plan) == cases[0].Seeded && strings.Contains(o.PlanPath, "seeded") && n%2 == 0:
			return nil, errors.New("provider exploded\nsecond line")
		case string(plan) == cases[0].Seeded:
			rev.Summary.Verdict = review.VerdictNotExecutable
			rev.Issues = []review.Issue{issue("ISSUE-0001", review.SeverityCritical, review.Category(d.Categories[0]), "x", planEv(d.PlanLines[0], d.PlanLines[0]))}
		case strings.Contains(o.PlanPath, "clean"):
			if n == 1 {
				rev.Issues = []review.Issue{issue("ISSUE-0001", review.SeverityCritical, review.CategoryAmbiguity, "x", planEv(1, 1))}
			}
		default:
			t.Errorf("plan path %s does not hold the expected plan", o.PlanPath)
		}
		return &plancritic.CheckResult{Review: rev}, nil
	}
	m, _ := ParseModel("z-ai/glm-5.3-flash")
	var progress strings.Builder
	results, err := Run(context.Background(), Config{Models: []ModelSpec{m}, Runs: 2, Parallel: 1, OutDir: out, Check: check, Progress: &progress}, cases)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 4 || calls.Load() != 4 {
		t.Fatalf("expected 4 reviews, got %d results and %d calls", len(results), calls.Load())
	}

	failed := 0
	for _, r := range results {
		if !r.OK {
			failed++
			if r.Variant != Seeded || !strings.Contains(r.Error, "exploded") {
				t.Errorf("unexpected failure: %+v", r)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("expected one failed review, got %d", failed)
	}
	st := Summarize(results)
	if len(st) != 1 {
		t.Fatalf("expected one model, got %d", len(st))
	}
	s := st[0]
	if s.Reviews != 3 || s.Failed != 1 || s.Found != 1 || s.Defects != 5 || s.CleanCritical != 1 || s.CleanRuns != 2 || s.VerdictOK != 3 || s.InputTokens != 3000 {
		t.Errorf("unexpected stats: %+v", s)
	}

	// Files: the plans, one report per completed review, and one line
	// per review split between results and errors.
	if _, err := os.Stat(filepath.Join(out, "plans", cases[0].ID, "seeded", "PLAN.md")); err != nil {
		t.Error(err)
	}
	reports, _ := filepath.Glob(filepath.Join(out, "reports", m.Slug(), "*.json"))
	if len(reports) != 3 {
		t.Errorf("expected 3 reports, got %v", reports)
	}
	if n := countLines(t, filepath.Join(out, "results.jsonl")); n != 3 {
		t.Errorf("results.jsonl has %d lines, want 3", n)
	}
	if n := countLines(t, filepath.Join(out, "errors.jsonl")); n != 1 {
		t.Errorf("errors.jsonl has %d lines, want 1", n)
	}
	if !strings.Contains(progress.String(), "[4/4]") || !strings.Contains(progress.String(), "FAIL") {
		t.Errorf("progress output: %s", progress.String())
	}

	md := Markdown(SummaryInfo{Date: "2026-12-04", Cases: 1, Defects: 5, Runs: 2,
		Prices: map[string]Price{m.String(): {Input: 0.15e-6, Output: 0.5e-6}}}, results)
	for _, want := range []string{
		"| `z-ai/glm-5.3-flash` | 0.15 / 0.50 | 1/5 (20%) |",
		"| 1/2 (50%) |", // clean runs with a CRITICAL
		"1000 / 200 | 0.0003 |",
		"## By defect",
		cases[0].ID + "/" + cases[0].Defects[0].ID + " | 1/1 |",
		"failed: provider exploded",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("summary is missing %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "second line") {
		t.Error("only the first line of an error belongs in the summary")
	}
}

func TestRunStopsLaunchingWhenCancelled(t *testing.T) {
	cases, err := LoadCorpus("../../eval/corpus")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	check := func(context.Context, plancritic.CheckOptions) (*plancritic.CheckResult, error) {
		// The first review cancels the run while holding the only slot.
		if calls.Add(1) == 1 {
			cancel()
		}
		return nil, errors.New("cancelled")
	}
	m, _ := ParseModel("z-ai/glm-5.3-flash")
	_, err = Run(ctx, Config{Models: []ModelSpec{m}, Runs: 3, Parallel: 1, OutDir: t.TempDir(), Check: check}, cases)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("expected context.Canceled, got %v", err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("no review should start after cancellation, got %d calls", n)
	}
}

func TestRunRejectsModelsSharingASlug(t *testing.T) {
	a, _ := ParseModel("openrouter:a/b:c")
	b, _ := ParseModel("openrouter:a/b_c")
	check := func(context.Context, plancritic.CheckOptions) (*plancritic.CheckResult, error) {
		t.Error("no review should run")
		return nil, errors.New("unreachable")
	}
	_, err := Run(context.Background(), Config{Models: []ModelSpec{a, b}, OutDir: t.TempDir(), Check: check}, []Case{{ID: "x", Profile: "general"}})
	if err == nil || !strings.Contains(err.Error(), "share the report directory") {
		t.Errorf("expected a slug collision error, got %v", err)
	}
	_, err = Run(context.Background(), Config{Models: []ModelSpec{a, a}, OutDir: t.TempDir(), Check: check}, []Case{{ID: "x", Profile: "general"}})
	if err == nil || !strings.Contains(err.Error(), "listed twice") {
		t.Errorf("expected a repeated-model error, got %v", err)
	}
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	n := 0
	for s := bufio.NewScanner(f); s.Scan(); {
		n++
	}
	return n
}
