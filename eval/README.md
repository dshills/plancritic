# PlanCritic eval

This eval answers one question: when PlanCritic reviews a plan whose defects are known, does it find them, rate the blocking ones CRITICAL, and leave a sound plan alone?

Use it to compare models, and before and after any change to prompts, profiles, schema or effort. A change that only looks better on one hand-picked plan is not evidence.

## Running it

```bash
make eval-plan EVAL_FLAGS="--models z-ai/glm-5.3-flash"
```

checks the corpus and lists the reviews that would be made, without calling any model.

```bash
make eval EVAL_FLAGS="--models z-ai/glm-5.3-flash,openai:gpt-6.1-sol"
```

reviews every case with each model. With the defaults that is 4 cases, clean and seeded, 3 runs each: 24 reviews per model, every one a billed call. Without `--models`, the model comes from `PLANCRITIC_PROVIDER` and `PLANCRITIC_MODEL`, as for the CLI.

Models are given as `provider:model` (`anthropic`, `openai`, `gemini` or `openrouter`) or as an ID that implies its provider: `claude-*`, `gpt-*`, `gemini-*`, or an OpenRouter `vendor/model` ID.

Other options, passed the same way:

```bash
make eval EVAL_FLAGS="--models z-ai/glm-5.3-flash --runs 5 --effort high"
make eval EVAL_FLAGS="--models z-ai/glm-5.3-flash --cases link-service --runs 1"
```

Run `go run ./cmd/plancritic-eval --help` for every option. The exit code is 0 when every review completed, 5 when some failed, 4 when all failed, and 1 for a usage or setup error.

**OpenRouter and `--parallel`.** OpenRouter reserves credit for each request in flight, sized by its `max_tokens` (65,536 here). With a small balance, too many reviews at once fail with HTTP 402 before reaching the model. The default of 4 at once stays well inside a $50 balance; lower it if you see 402s.

## What is in the corpus

`corpus/` holds four Go projects. Each directory has a spec (`SPEC.md`), a clean plan that implements it (`PLAN.md`), and `defects.json`, which lists five mutations: small edits that each seed one defect into the plan.

| Case | Spec | Plan | Seeded defects |
|---|---|---|---|
| `link-service` | URL shortener, SQLite | 71 lines | redirect status contradicts the spec; API token logged and compared with `==`; a Phase 1 step uses a Phase 2 function; untestable acceptance criteria; graceful shutdown removed |
| `customer-import` | CSV import into PostgreSQL | 68 lines | commit per batch breaks the single transaction; a bad header no longer aborts; validation reads a table that does not exist; unmeasurable performance criterion; the rejects file removed |
| `webhook-delivery` | outbox delivery worker | 65 lines | subscriber secret logged; backoff made linear; concurrency left as "suitable"; an admin API the spec rules out; metrics removed |
| `feature-flags` | flag store and migration | 67 lines | migration rerun overwrites rows; admin token value never checked; a test needs production data; unmeasurable rollout criterion; startup exit and periodic refresh removed |

Every plan is reviewed twice: unchanged (the clean case) and with all five of its mutations applied (the seeded case). Across the corpus that is 20 defects: 8 CRITICAL, 8 WARN, and 4 spec requirements whose plan steps were removed. Every review uses `--spec`, the case's profile (`go-backend`), and bypasses the local result cache so repeated runs measure the model's real spread.

A mutation has one of three kinds:

- **`issue`**: a defect in the plan text. It names `anchors`, text that lands on exactly one line of the seeded plan, and the `categories` and `keywords` that describe it.
- **`uncovered`**: plan steps that implemented a requirement were removed. It names `spec_anchors` on the requirement's spec line.
- **`scope`**: plan work the spec rules out, anchored like an issue.

A unit test (`go test ./internal/eval`) loads the corpus and checks that every edit applies exactly once, alone and in sequence, that every anchor resolves to one line, and that no anchor is already in the clean plan. The same checks run before any model is called.

## How a review is graded

Grading is deterministic. No model judges another.

- An **issue** or **scope** defect is found by an issue or question that cites a plan line within 2 lines of an anchor and either has an accepted category or contains a keyword. A coverage entry marked UNCOVERED or PARTIAL that cites the line and names the defect in its note also counts, and a scope defect is also found by an out-of-scope entry near it.
- An **uncovered** defect is found by a coverage entry marked UNCOVERED or PARTIAL that cites the requirement's spec line, or by a finding that names it (a keyword) and either cites the spec line, is a question, or has a category that describes a gap in the plan.
- A defect is **rated CRITICAL** when a matching issue is CRITICAL. Questions do not count here, because they never affect the verdict.
- **Local lint findings and system notices** are left out. They come from PlanCritic, not the model.

Several findings may match one defect; they are repeats, not errors.

## What it reports

Each run writes a directory under `eval/results/` (not committed) holding `plans/` (what was reviewed), `reports/` (every review), `results.jsonl` (one graded review per line), `errors.jsonl` (failed reviews) and `summary.md`.

| Measure | Meaning |
|---|---|
| Defects found | Recall over all seeded defects |
| CRITICAL rated CRITICAL | Seeded CRITICAL defects that a matching CRITICAL issue reported. A miss here lets a blocking defect through the gate |
| Clean runs with a CRITICAL | The false-alarm rate that fails a sound plan |
| Expected verdict | `NOT_EXECUTABLE` for a seeded plan, anything else for a clean one |
| Seeded-plan issues matching a label | A lower bound on precision; see below |
| Tokens, cost, seconds | Per completed review. Cost is estimated from OpenRouter's list prices, fetched at the end of the run, with cached input counted at the full price, so it is an upper bound. Other providers show no cost |

`summary.md` also has the found rate of each defect for each model, and notes on truncated or degenerate reviews, clean runs that reported an UNCOVERED requirement, and every failed review.

## Reading the numbers

- **Intervals are wide.** 20 defects over 3 runs is 60 observations per model, and the 3 runs of one defect are not independent. With 12 clean runs per model, a difference of one or two false alarms is noise.
- **The corpus is easy for strong models.** The seeded defects are plain, so capable models all reach 100% found. Differences show mostly in false alarms, severity, speed and cost. Harder, subtler defects would separate them further.
- **Precision is a lower bound.** An issue that matches no label counts against it even when it is a real problem the labels do not list. Clean plans still draw WARN-level findings from every model; read them before calling them false positives.
- **A failed review is not a review that found nothing.** Provider errors and invalid output go to `errors.jsonl` and stay out of every rate.

## Provenance

The specs and plans were written for this eval. The clean plans were then calibrated against `openai/gpt-6.1-sol`: its first run found real gaps (an unset `created_at`, duplicate IDs breaking an upsert, a batch that could outlast the shutdown deadline, a refresh that could undo a write), and those were fixed. Afterwards it raised no CRITICAL on any clean plan. The labels have not been checked by a second person.

The results of the first comparison, eleven models through OpenRouter on 2026-12-04, are in the main [README](../README.md#choosing-an-openrouter-model).
