// Command plancritic-eval reviews a corpus of plans with seeded defects
// with one or more models and grades the reviews. See eval/README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dshills/plancritic/internal/eval"
	"github.com/dshills/plancritic/pkg/plancritic"
)

const openrouterModelsURL = "https://openrouter.ai/api/v1/models"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// Exit codes: 0 every review completed, 1 usage or setup error, 4 every
// review failed, 5 some reviews failed.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plancritic-eval", flag.ContinueOnError)
	fs.SetOutput(stderr)
	corpus := fs.String("corpus", "eval/corpus", "corpus directory")
	models := fs.String("models", "", "comma-separated models, as provider:model or an ID that implies its provider (default: PLANCRITIC_PROVIDER and PLANCRITIC_MODEL)")
	casesFlag := fs.String("cases", "", "comma-separated case IDs to run (default: all)")
	runs := fs.Int("runs", 3, "reviews of each plan per model")
	parallel := fs.Int("parallel", 4, "reviews in flight at once")
	effort := fs.String("effort", "", "reasoning effort for every review (default: each model's own)")
	timeout := fs.String("timeout", "10m", "timeout for each review's model call")
	maxTokens := fs.Int("max-tokens", 65536, "max response tokens per review")
	out := fs.String("out", "", "output directory (default: eval/results/<UTC timestamp>)")
	dryRun := fs.Bool("dry-run", false, "check the corpus and list the reviews without calling any model")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "Usage: plancritic-eval [flags]\n\nReviews every corpus case clean and seeded with each model, grades the reviews\nand writes summary.md. Every review is a billed model call.\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	fail := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "plancritic-eval: "+format+"\n", a...)
		return 1
	}

	cases, err := eval.LoadCorpus(*corpus)
	if err != nil {
		return fail("%v", err)
	}
	if *casesFlag != "" {
		cases, err = selectCases(cases, *casesFlag)
		if err != nil {
			return fail("%v", err)
		}
	}
	specs, err := parseModels(*models)
	if err != nil {
		return fail("%v", err)
	}
	if *runs < 1 || *parallel < 1 {
		return fail("--runs and --parallel must be at least 1")
	}

	cfg := eval.Config{
		Models: specs, Runs: *runs, Parallel: *parallel, Effort: *effort,
		Timeout: *timeout, MaxTokens: *maxTokens, Check: plancritic.Check, Progress: stderr,
	}
	defects := 0
	for _, c := range cases {
		defects += len(c.Defects)
	}
	jobs := eval.Jobs(cfg, cases)
	_, _ = fmt.Fprintf(stdout, "%d cases, %d seeded defects, %d model(s) x %d run(s): %d reviews\n",
		len(cases), defects, len(specs), *runs, len(jobs))
	for _, m := range specs {
		_, _ = fmt.Fprintf(stdout, "  %s (provider %s)\n", m, m.Provider)
	}
	if *dryRun {
		return 0
	}

	cfg.OutDir = *out
	if cfg.OutDir == "" {
		cfg.OutDir = filepath.Join("eval", "results", time.Now().UTC().Format("20060102T150405Z"))
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return fail("%v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	results, runErr := eval.Run(ctx, cfg, cases)

	info := eval.SummaryInfo{
		Date: time.Now().UTC().Format("2006-01-02"), Cases: len(cases), Defects: defects,
		Runs: *runs, Effort: *effort, Prices: fetchPrices(ctx, specs, stderr),
	}
	summary := eval.Markdown(info, results)
	path := filepath.Join(cfg.OutDir, "summary.md")
	if err := os.WriteFile(path, []byte(summary), 0o644); err != nil {
		return fail("%v", err)
	}
	_, _ = fmt.Fprint(stdout, "\n"+summary)
	_, _ = fmt.Fprintf(stdout, "\nWrote %s\n", path)
	if runErr != nil {
		return fail("%v", runErr)
	}

	failed := 0
	for _, r := range results {
		if !r.OK {
			failed++
		}
	}
	switch {
	case failed == 0:
		return 0
	case failed == len(results):
		return 4
	default:
		return 5
	}
}

func parseModels(list string) ([]eval.ModelSpec, error) {
	if strings.TrimSpace(list) == "" {
		provider, model := os.Getenv("PLANCRITIC_PROVIDER"), os.Getenv("PLANCRITIC_MODEL")
		if model == "" {
			return nil, fmt.Errorf("no models: pass --models or set PLANCRITIC_MODEL")
		}
		if provider != "" {
			list = provider + ":" + model
		} else {
			list = model
		}
	}
	var specs []eval.ModelSpec
	seen := make(map[string]bool)
	for s := range strings.SplitSeq(list, ",") {
		if strings.TrimSpace(s) == "" {
			continue
		}
		m, err := eval.ParseModel(s)
		if err != nil {
			return nil, err
		}
		if !seen[m.String()] {
			seen[m.String()] = true
			specs = append(specs, m)
		}
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("no models given")
	}
	return specs, nil
}

func selectCases(all []eval.Case, list string) ([]eval.Case, error) {
	byID := make(map[string]eval.Case, len(all))
	for _, c := range all {
		byID[c.ID] = c
	}
	var out []eval.Case
	for id := range strings.SplitSeq(list, ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		c, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("unknown case %q", id)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--cases selected nothing")
	}
	return out, nil
}

// fetchPrices reads OpenRouter's public model list for the list prices of
// any OpenRouter models in the run. Prices only feed the cost estimate,
// so a failure is reported and the cost column left empty.
func fetchPrices(ctx context.Context, specs []eval.ModelSpec, stderr io.Writer) map[string]eval.Price {
	want := make(map[string]string) // OpenRouter ID -> model as reported
	for _, m := range specs {
		if m.Provider == "openrouter" {
			want[m.Model] = m.String()
		}
	}
	if len(want) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	prices, err := openrouterPrices(ctx, openrouterModelsURL)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "plancritic-eval: no prices, cost not estimated: %v\n", err)
		return nil
	}
	out := make(map[string]eval.Price)
	for id, name := range want {
		if p, ok := prices[id]; ok {
			out[name] = p
		}
	}
	return out
}

func openrouterPrices(ctx context.Context, url string) (map[string]eval.Price, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s returned %d", url, resp.StatusCode)
	}
	var body struct {
		Data []struct {
			ID      string `json:"id"`
			Pricing struct {
				Prompt     string `json:"prompt"`
				Completion string `json:"completion"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&body); err != nil {
		return nil, err
	}
	out := make(map[string]eval.Price, len(body.Data))
	for _, m := range body.Data {
		in, err1 := strconv.ParseFloat(m.Pricing.Prompt, 64)
		outP, err2 := strconv.ParseFloat(m.Pricing.Completion, 64)
		if err1 == nil && err2 == nil {
			out[m.ID] = eval.Price{Input: in, Output: outP}
		}
	}
	return out, nil
}
