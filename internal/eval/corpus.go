// Package eval measures how well a model reviews plans whose defects are
// known. A corpus case is a spec, a clean plan that implements it, and a
// list of mutations that each seed one defect into the plan. Every case is
// reviewed twice, clean and with all of its mutations applied, and the
// reviews are graded deterministically: no model judges another.
package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Mutation kinds.
const (
	// KindIssue is a defect in the plan text, found by a finding that
	// cites a line near the defect and is about the same thing.
	KindIssue = "issue"
	// KindUncovered is a spec requirement whose plan steps were removed,
	// found through the coverage matrix or a finding that names it.
	KindUncovered = "uncovered"
	// KindScope is plan work the spec rules out, found through the
	// coverage matrix's out-of-scope list or a finding near it.
	KindScope = "scope"
)

// Label severities. COVERAGE marks an uncovered requirement, which is
// graded by whether it was found, not by the severity it was given.
const (
	SeverityCritical = "CRITICAL"
	SeverityWarn     = "WARN"
	SeverityCoverage = "COVERAGE"
)

// Edit replaces Find, which must occur exactly once, with Replace.
type Edit struct {
	Find    string `json:"find"`
	Replace string `json:"replace"`
}

// Mutation seeds one defect into a case's plan.
type Mutation struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Note     string `json:"note"`
	Edits    []Edit `json:"edits"`
	// Anchors are text, each on exactly one line of the seeded plan, that
	// a finding about this defect should cite.
	Anchors []string `json:"anchors,omitempty"`
	// SpecAnchors are text, each on exactly one line of the spec, naming
	// the requirement an uncovered defect leaves unplanned.
	SpecAnchors []string `json:"spec_anchors,omitempty"`
	// Categories are the issue categories that correctly describe it.
	Categories []string `json:"categories,omitempty"`
	// Keywords are phrases, matched case-insensitively, that a finding
	// about this defect would use.
	Keywords []string `json:"keywords"`
}

// CaseFile is the contents of a case's defects.json.
type CaseFile struct {
	ID         string     `json:"id"`
	Profile    string     `json:"profile"`
	Provenance string     `json:"provenance"`
	Mutations  []Mutation `json:"mutations"`
}

// Defect is a mutation resolved against the seeded plan and the spec.
type Defect struct {
	ID         string
	Kind       string
	Severity   string
	Categories []string
	Keywords   []string // lower case
	PlanLines  []int    // 1-based lines of Anchors in the seeded plan
	SpecLines  []int    // 1-based lines of SpecAnchors in the spec
}

// Case is one loaded, checked corpus case.
type Case struct {
	ID      string
	Profile string
	Spec    string
	Plan    string // clean
	Seeded  string // with every mutation applied
	Defects []Defect
}

// LoadCorpus reads every case directory under dir (each holding SPEC.md,
// PLAN.md and defects.json), applies its mutations and resolves its
// anchors. It fails on the first case that does not check out, so a
// corpus edit that breaks a label is caught before any model is called.
func LoadCorpus(dir string) ([]Case, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no cases in %s", dir)
	}
	cases := make([]Case, 0, len(names))
	for _, name := range names {
		c, err := loadCase(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("case %s: %w", name, err)
		}
		cases = append(cases, c)
	}
	return cases, nil
}

func loadCase(dir string) (Case, error) {
	read := func(name string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		return string(b), err
	}
	spec, err := read("SPEC.md")
	if err != nil {
		return Case{}, err
	}
	plan, err := read("PLAN.md")
	if err != nil {
		return Case{}, err
	}
	raw, err := read("defects.json")
	if err != nil {
		return Case{}, err
	}
	var cf CaseFile
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cf); err != nil {
		return Case{}, fmt.Errorf("defects.json: %w", err)
	}
	if cf.ID != filepath.Base(dir) {
		return Case{}, fmt.Errorf("defects.json id %q does not match the directory name", cf.ID)
	}
	return BuildCase(cf, spec, plan)
}

// BuildCase checks cf against spec and plan and resolves its defects.
// Each mutation must apply to the clean plan on its own as well as in
// sequence with the others, so that no label depends on another.
func BuildCase(cf CaseFile, spec, plan string) (Case, error) {
	if cf.Profile == "" {
		return Case{}, fmt.Errorf("profile is required")
	}
	if len(cf.Mutations) == 0 {
		return Case{}, fmt.Errorf("no mutations")
	}
	seen := make(map[string]bool)
	for _, m := range cf.Mutations {
		if err := checkMutation(m); err != nil {
			return Case{}, fmt.Errorf("mutation %s: %w", m.ID, err)
		}
		if seen[m.ID] {
			return Case{}, fmt.Errorf("duplicate mutation id %q", m.ID)
		}
		seen[m.ID] = true
		if _, err := applyEdits(plan, m.Edits); err != nil {
			return Case{}, fmt.Errorf("mutation %s on the clean plan: %w", m.ID, err)
		}
		for _, a := range m.Anchors {
			if strings.Contains(plan, a) {
				return Case{}, fmt.Errorf("mutation %s: anchor %q is already in the clean plan", m.ID, a)
			}
		}
	}

	seeded := plan
	for _, m := range cf.Mutations {
		var err error
		if seeded, err = applyEdits(seeded, m.Edits); err != nil {
			return Case{}, fmt.Errorf("mutation %s in sequence: %w", m.ID, err)
		}
	}

	c := Case{ID: cf.ID, Profile: cf.Profile, Spec: spec, Plan: plan, Seeded: seeded}
	for _, m := range cf.Mutations {
		d := Defect{ID: m.ID, Kind: m.Kind, Severity: m.Severity, Categories: m.Categories}
		for _, k := range m.Keywords {
			d.Keywords = append(d.Keywords, strings.ToLower(k))
		}
		for _, a := range m.Anchors {
			ln, err := uniqueLine(seeded, a)
			if err != nil {
				return Case{}, fmt.Errorf("mutation %s: seeded plan: %w", m.ID, err)
			}
			d.PlanLines = append(d.PlanLines, ln)
		}
		for _, a := range m.SpecAnchors {
			ln, err := uniqueLine(spec, a)
			if err != nil {
				return Case{}, fmt.Errorf("mutation %s: spec: %w", m.ID, err)
			}
			d.SpecLines = append(d.SpecLines, ln)
		}
		c.Defects = append(c.Defects, d)
	}
	return c, nil
}

func checkMutation(m Mutation) error {
	if m.ID == "" {
		return fmt.Errorf("id is required")
	}
	if len(m.Edits) == 0 {
		return fmt.Errorf("no edits")
	}
	if len(m.Keywords) == 0 {
		return fmt.Errorf("no keywords")
	}
	switch m.Kind {
	case KindIssue, KindScope:
		if len(m.Anchors) == 0 {
			return fmt.Errorf("a %s mutation needs plan anchors", m.Kind)
		}
		if m.Severity != SeverityCritical && m.Severity != SeverityWarn {
			return fmt.Errorf("severity %q: want CRITICAL or WARN", m.Severity)
		}
	case KindUncovered:
		if len(m.SpecAnchors) == 0 {
			return fmt.Errorf("an uncovered mutation needs spec anchors")
		}
		if m.Severity != SeverityCoverage {
			return fmt.Errorf("severity %q: an uncovered mutation is COVERAGE", m.Severity)
		}
	default:
		return fmt.Errorf("unknown kind %q", m.Kind)
	}
	return nil
}

func applyEdits(text string, edits []Edit) (string, error) {
	for _, e := range edits {
		if n := strings.Count(text, e.Find); n != 1 {
			return "", fmt.Errorf("edit text found %d times, want 1: %q", n, truncate(e.Find, 60))
		}
		text = strings.Replace(text, e.Find, e.Replace, 1)
	}
	return text, nil
}

// uniqueLine returns the 1-based number of the only line containing needle.
func uniqueLine(text, needle string) (int, error) {
	found := 0
	var lines []int
	for i, l := range strings.Split(text, "\n") {
		if strings.Contains(l, needle) {
			found++
			lines = append(lines, i+1)
		}
	}
	if found != 1 {
		return 0, fmt.Errorf("anchor %q is on %d lines %v, want 1", needle, found, lines)
	}
	return lines[0], nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
