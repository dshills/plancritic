package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dshills/plancritic/internal/review"
	"github.com/dshills/plancritic/pkg/plancritic"
)

// ModelSpec names a model to evaluate.
type ModelSpec struct {
	Provider string
	Model    string
}

// String is the model as given on the command line, minus a provider
// prefix that its ID already implies.
func (m ModelSpec) String() string {
	if plancritic.ProviderForModel(m.Model) == m.Provider {
		return m.Model
	}
	return m.Provider + ":" + m.Model
}

// Slug is a file-name-safe form of the model.
func (m ModelSpec) Slug() string {
	r := strings.NewReplacer("/", "__", ":", "_", " ", "_")
	return r.Replace(m.String())
}

// ParseModel accepts "provider:model" or a model ID that implies its
// provider (claude-*, gpt-*, gemini-*, or an OpenRouter vendor/model ID).
func ParseModel(s string) (ModelSpec, error) {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ":"); i > 0 && plancritic.IsSupportedProvider(s[:i]) {
		if s[i+1:] == "" {
			return ModelSpec{}, fmt.Errorf("%q: no model after the provider", s)
		}
		return ModelSpec{Provider: strings.ToLower(s[:i]), Model: s[i+1:]}, nil
	}
	p := plancritic.ProviderForModel(s)
	if p == "" {
		return ModelSpec{}, fmt.Errorf("%q: give it as provider:model (anthropic, openai, gemini or openrouter)", s)
	}
	return ModelSpec{Provider: p, Model: s}, nil
}

// CheckFunc reviews one plan. It is plancritic.Check outside tests.
type CheckFunc func(context.Context, plancritic.CheckOptions) (*plancritic.CheckResult, error)

// Config controls a run.
type Config struct {
	Models   []ModelSpec
	Runs     int
	Parallel int
	// Effort is passed to every review; empty uses each model's default.
	Effort    string
	Timeout   string
	MaxTokens int
	// OutDir receives the reviewed plans, every report, results.jsonl,
	// errors.jsonl and summary.md.
	OutDir string
	Check  CheckFunc
	// Progress receives one line per finished review; nil discards them.
	Progress io.Writer
}

// Job is one review to run.
type Job struct {
	Model   ModelSpec
	Case    *Case
	Variant Variant
	Run     int
}

// Jobs lists every review a run makes, model by model.
func Jobs(cfg Config, cases []Case) []Job {
	var jobs []Job
	for _, m := range cfg.Models {
		for i := range cases {
			for _, v := range []Variant{Clean, Seeded} {
				for r := 1; r <= cfg.Runs; r++ {
					jobs = append(jobs, Job{Model: m, Case: &cases[i], Variant: v, Run: r})
				}
			}
		}
	}
	return jobs
}

// Result is the outcome of one review.
type Result struct {
	Model   string  `json:"model"`
	Case    string  `json:"case"`
	Variant Variant `json:"variant"`
	Run     int     `json:"run"`
	OK      bool    `json:"ok"`
	Error   string  `json:"error,omitempty"`
	Seconds float64 `json:"seconds"`
	// Usage is the review's token accounting (absent on failure).
	Usage      *review.Usage `json:"usage,omitempty"`
	Truncated  bool          `json:"truncated,omitempty"`
	Degenerate bool          `json:"degenerate,omitempty"`
	// ReducedEffort is set when the review was retried at a lower effort
	// after the model spent its output cap reasoning.
	ReducedEffort string `json:"reduced_effort,omitempty"`
	Grade         *Grade `json:"grade,omitempty"`
}

// Run makes every review in Jobs(cfg, cases), Parallel at a time, and
// grades each one. Reviews that fail are recorded, not retried; they are
// left out of every rate. The returned results are in job order.
func Run(ctx context.Context, cfg Config, cases []Case) (_ []Result, err error) {
	if cfg.Runs < 1 {
		cfg.Runs = 1
	}
	if cfg.Parallel < 1 {
		cfg.Parallel = 1
	}
	progress := cfg.Progress
	if progress == nil {
		progress = io.Discard
	}
	// Reports are filed by model slug, so two models must not share one.
	slugs := make(map[string]string, len(cfg.Models))
	for _, m := range cfg.Models {
		if other, ok := slugs[m.Slug()]; ok {
			if other == m.String() {
				return nil, fmt.Errorf("model %s is listed twice", m)
			}
			return nil, fmt.Errorf("models %s and %s would share the report directory %s; run them separately", other, m, m.Slug())
		}
		slugs[m.Slug()] = m.String()
	}
	if err := writePlans(cfg.OutDir, cases); err != nil {
		return nil, err
	}
	// A write error can surface only when the file is closed, so a close
	// error is the run's error unless an earlier one is already set.
	create := func(name string) (*os.File, error) {
		return os.Create(filepath.Join(cfg.OutDir, name))
	}
	closeInto := func(f *os.File) {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}
	resultsF, err := create("results.jsonl")
	if err != nil {
		return nil, err
	}
	defer closeInto(resultsF)
	errorsF, err := create("errors.jsonl")
	if err != nil {
		return nil, err
	}
	defer closeInto(errorsF)

	jobs := Jobs(cfg, cases)
	results := make([]Result, len(jobs))
	var mu sync.Mutex
	var writeErr error
	done := 0
	sem := make(chan struct{}, cfg.Parallel)
	var wg sync.WaitGroup
admit:
	for i, job := range jobs {
		// Wait for a free slot, but stop launching reviews as soon as the
		// run is cancelled.
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break admit
		}
		if ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func(i int, job Job) {
			defer wg.Done()
			defer func() { <-sem }()
			res := runJob(ctx, cfg, job)
			line, err := json.Marshal(res)
			mu.Lock()
			defer mu.Unlock()
			results[i] = res
			done++
			f := resultsF
			if !res.OK {
				f = errorsF
			}
			if err == nil {
				_, err = f.Write(append(line, '\n'))
			}
			if err != nil && writeErr == nil {
				writeErr = err
			}
			status := "ok  "
			detail := ""
			if !res.OK {
				status, detail = "FAIL", "  "+firstLine(res.Error)
			}
			_, _ = fmt.Fprintf(progress, "[%d/%d] %s %s %s-%s-%d %.0fs%s\n",
				done, len(jobs), status, res.Model, res.Case, res.Variant, res.Run, res.Seconds, detail)
		}(i, job)
	}
	wg.Wait()
	if cerr := ctx.Err(); cerr != nil {
		return results, cerr
	}
	return results, writeErr
}

// planPaths is where a case's spec and the reviewed plan of a variant
// are written. The plan keeps the name PLAN.md so every review cites the
// same file name.
func planPaths(outDir, caseID string, v Variant) (spec, plan string) {
	dir := filepath.Join(outDir, "plans", caseID)
	return filepath.Join(dir, "SPEC.md"), filepath.Join(dir, string(v), "PLAN.md")
}

func writePlans(outDir string, cases []Case) error {
	for _, c := range cases {
		spec, clean := planPaths(outDir, c.ID, Clean)
		_, seeded := planPaths(outDir, c.ID, Seeded)
		for path, text := range map[string]string{spec: c.Spec, clean: c.Plan, seeded: c.Seeded} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

func runJob(ctx context.Context, cfg Config, job Job) Result {
	res := Result{Model: job.Model.String(), Case: job.Case.ID, Variant: job.Variant, Run: job.Run}
	spec, plan := planPaths(cfg.OutDir, job.Case.ID, job.Variant)

	opts := plancritic.DefaultCheckOptions()
	opts.Version = "eval"
	opts.PlanPath = plan
	opts.SpecPath = spec
	opts.ProfileName = job.Case.Profile
	opts.ProviderName = job.Model.Provider
	opts.Model = job.Model.Model
	opts.Effort = cfg.Effort
	// Every review must reach the model, so repeated runs measure its
	// real spread rather than replaying a stored answer.
	opts.NoResultCache = true
	if cfg.Timeout != "" {
		opts.Timeout = cfg.Timeout
	}
	if cfg.MaxTokens > 0 {
		opts.MaxTokens = cfg.MaxTokens
	}

	start := time.Now()
	out, err := cfg.Check(ctx, opts)
	res.Seconds = time.Since(start).Seconds()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if out == nil || out.Review == nil {
		res.Error = "no review returned"
		return res
	}
	rev := out.Review
	report, err := json.MarshalIndent(rev, "", "  ")
	if err == nil {
		dir := filepath.Join(cfg.OutDir, "reports", job.Model.Slug())
		if err = os.MkdirAll(dir, 0o755); err == nil {
			err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%s-%d.json", job.Case.ID, job.Variant, job.Run)), report, 0o644)
		}
	}
	if err != nil {
		res.Error = "write report: " + err.Error()
		return res
	}
	g := GradeReview(*job.Case, job.Variant, rev)
	res.OK = true
	res.Grade = &g
	res.Usage = rev.Meta.Usage
	res.Truncated = rev.Meta.Truncated
	res.Degenerate = rev.Meta.Degenerate
	res.ReducedEffort = rev.Meta.ReducedEffort
	return res
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return truncate(s, 200)
}
