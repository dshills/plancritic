package eval

import (
	"strings"
	"testing"
)

func TestCorpusLoads(t *testing.T) {
	cases, err := LoadCorpus("../../eval/corpus")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 4 {
		t.Fatalf("expected 4 cases, got %d", len(cases))
	}
	counts := map[string]int{}
	kinds := map[string]int{}
	for _, c := range cases {
		if len(c.Defects) != 5 {
			t.Errorf("%s: expected 5 defects, got %d", c.ID, len(c.Defects))
		}
		if c.Seeded == c.Plan {
			t.Errorf("%s: seeded plan equals the clean plan", c.ID)
		}
		for _, d := range c.Defects {
			counts[d.Severity]++
			kinds[d.Kind]++
			if d.Kind == KindUncovered && len(d.SpecLines) == 0 {
				t.Errorf("%s/%s: no spec lines", c.ID, d.ID)
			}
			if d.Kind != KindUncovered && len(d.PlanLines) == 0 {
				t.Errorf("%s/%s: no plan lines", c.ID, d.ID)
			}
		}
	}
	if counts[SeverityCritical] != 8 || counts[SeverityWarn] != 8 || counts[SeverityCoverage] != 4 {
		t.Errorf("severity counts = %v, want 8 CRITICAL, 8 WARN, 4 COVERAGE", counts)
	}
	if kinds[KindScope] != 1 {
		t.Errorf("kind counts = %v", kinds)
	}
}

const testPlan = "# Plan\n1. Step one.\n2. Step two.\n3. Step three.\n"
const testSpec = "# Spec\n- **R-1** one\n- **R-2** two\n"

func mutation(id string, edits ...Edit) Mutation {
	return Mutation{ID: id, Kind: KindIssue, Severity: SeverityWarn, Edits: edits, Keywords: []string{"x"}}
}

func TestBuildCaseRejectsBrokenLabels(t *testing.T) {
	ok := func() Mutation {
		m := mutation("a", Edit{Find: "Step two.", Replace: "Step two, changed."})
		m.Anchors = []string{"changed"}
		return m
	}
	tests := []struct {
		name string
		muts []Mutation
		want string
	}{
		{"edit missing", []Mutation{func() Mutation { m := ok(); m.Edits[0].Find = "nowhere"; return m }()}, "found 0 times"},
		{"edit ambiguous", []Mutation{func() Mutation { m := ok(); m.Edits[0].Find = "Step"; return m }()}, "found 3 times"},
		{"anchor on two lines", []Mutation{func() Mutation {
			m := ok()
			m.Edits[0].Replace = "Step two, changed.\nAlso changed."
			return m
		}()}, "on 2 lines"},
		{"anchor in clean plan", []Mutation{func() Mutation { m := ok(); m.Anchors = []string{"Step one"}; return m }()}, "already in the clean plan"},
		{"depends on another mutation", []Mutation{ok(), func() Mutation {
			m := mutation("b", Edit{Find: "changed", Replace: "changed again"})
			m.Anchors = []string{"again"}
			return m
		}()}, "on the clean plan"},
		{"duplicate id", []Mutation{ok(), func() Mutation {
			m := mutation("a", Edit{Find: "Step three.", Replace: "Step 3."})
			m.Anchors = []string{"Step 3."}
			return m
		}()}, "duplicate"},
		{"unknown kind", []Mutation{func() Mutation { m := ok(); m.Kind = "typo"; return m }()}, "unknown kind"},
		{"issue without anchors", []Mutation{func() Mutation { m := ok(); m.Anchors = nil; return m }()}, "needs plan anchors"},
		{"bad severity", []Mutation{func() Mutation { m := ok(); m.Severity = "INFO"; return m }()}, "want CRITICAL or WARN"},
		{"uncovered without spec anchors", []Mutation{func() Mutation {
			m := ok()
			m.Kind, m.Severity, m.Anchors = KindUncovered, SeverityCoverage, nil
			return m
		}()}, "spec anchors"},
		{"no keywords", []Mutation{func() Mutation { m := ok(); m.Keywords = nil; return m }()}, "no keywords"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := BuildCase(CaseFile{ID: "c", Profile: "general", Mutations: tt.muts}, testSpec, testPlan)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("want an error containing %q, got %v", tt.want, err)
			}
		})
	}

	c, err := BuildCase(CaseFile{ID: "c", Profile: "general", Mutations: []Mutation{ok()}}, testSpec, testPlan)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Defects) != 1 || c.Defects[0].PlanLines[0] != 3 || !strings.Contains(c.Seeded, "Step two, changed.") {
		t.Errorf("unexpected case: %+v", c)
	}
}
