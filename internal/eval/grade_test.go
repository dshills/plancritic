package eval

import (
	"testing"

	"github.com/dshills/plancritic/internal/review"
)

// gradeCase has one defect of each kind. In the seeded plan the issue's
// anchor is on line 5 and the scope item's on line 9; the uncovered
// requirement is on spec line 3.
func gradeCase() Case {
	return Case{
		ID: "g",
		Defects: []Defect{
			{ID: "iss", Kind: KindIssue, Severity: SeverityCritical, Categories: []string{"CONTRADICTION"}, Keywords: []string{"alpha"}, PlanLines: []int{5}},
			{ID: "unc", Kind: KindUncovered, Severity: SeverityCoverage, Keywords: []string{"metrics"}, SpecLines: []int{3}},
			{ID: "scp", Kind: KindScope, Severity: SeverityWarn, Categories: []string{"SCOPE_CREEP_RISK"}, Keywords: []string{"admin"}, PlanLines: []int{9}},
		},
	}
}

func planEv(start, end int) []review.Evidence {
	return []review.Evidence{{Source: "plan", Path: "PLAN.md", LineStart: start, LineEnd: end}}
}

func specEv(line int) []review.Evidence {
	return []review.Evidence{{Source: "context", Path: "SPEC.md", LineStart: line, LineEnd: line}}
}

func issue(id string, sev review.Severity, cat review.Category, title string, ev []review.Evidence) review.Issue {
	return review.Issue{ID: id, Severity: sev, Category: cat, Title: title, Evidence: ev}
}

func defectGrade(t *testing.T, g Grade, id string) DefectGrade {
	t.Helper()
	for _, d := range g.Defects {
		if d.ID == id {
			return d
		}
	}
	t.Fatalf("no grade for %s", id)
	return DefectGrade{}
}

func TestGradeIssueDefect(t *testing.T) {
	tests := []struct {
		name     string
		is       review.Issue
		found    bool
		critical bool
	}{
		{"near with category", issue("I1", review.SeverityCritical, review.CategoryContradiction, "x", planEv(7, 7)), true, true},
		{"near with keyword", issue("I1", review.SeverityWarn, review.CategoryAmbiguity, "Alpha is wrong", planEv(3, 3)), true, false},
		{"near, unrelated", issue("I1", review.SeverityCritical, review.CategoryRiskSecurity, "x", planEv(5, 5)), false, false},
		{"far with category", issue("I1", review.SeverityCritical, review.CategoryContradiction, "alpha", planEv(8, 9)), false, false},
		{"range spanning the anchor", issue("I1", review.SeverityCritical, review.CategoryContradiction, "x", planEv(1, 12)), true, true},
		{"spec evidence only", issue("I1", review.SeverityCritical, review.CategoryContradiction, "x", specEv(5)), false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rev := &review.Review{Issues: []review.Issue{tt.is}}
			d := defectGrade(t, GradeReview(gradeCase(), Seeded, rev), "iss")
			if d.Found != tt.found || d.RatedCritical != tt.critical {
				t.Errorf("found=%v critical=%v, want %v %v", d.Found, d.RatedCritical, tt.found, tt.critical)
			}
		})
	}
}

func TestGradeIgnoresLocalAndSystemFindings(t *testing.T) {
	local := issue("LINT", review.SeverityCritical, review.CategoryContradiction, "alpha", planEv(5, 5))
	local.Tags = []string{"local"}
	system := issue("SYS", review.SeverityCritical, review.CategoryContradiction, "alpha", planEv(5, 5))
	system.Tags = []string{"system", "truncated"}
	g := GradeReview(gradeCase(), Seeded, &review.Review{Issues: []review.Issue{local, system}})
	if defectGrade(t, g, "iss").Found || g.HasCritical || g.ModelIssues != 0 {
		t.Errorf("local and system findings must not count: %+v", g)
	}
}

func TestGradeQuestionFindsByKeyword(t *testing.T) {
	q := review.Question{ID: "Q1", Severity: review.SeverityWarn, Question: "Why ALPHA?", Evidence: planEv(6, 6)}
	g := GradeReview(gradeCase(), Seeded, &review.Review{Questions: []review.Question{q}})
	d := defectGrade(t, g, "iss")
	if !d.Found || d.RatedCritical {
		t.Errorf("a question naming the defect near it should find it, not rate it: %+v", d)
	}
}

func TestGradeUncoveredDefect(t *testing.T) {
	cov := func(status review.CoverageStatus, line int) *review.Coverage {
		return &review.Coverage{Requirements: []review.Requirement{{ID: "REQ-1", Status: status, SpecEvidence: specEv(line)}}}
	}
	tests := []struct {
		name  string
		rev   review.Review
		found bool
	}{
		{"coverage partial", review.Review{Coverage: cov(review.CoveragePartial, 3)}, true},
		{"coverage uncovered nearby", review.Review{Coverage: cov(review.CoverageUncovered, 5)}, true},
		{"coverage covered", review.Review{Coverage: cov(review.CoverageCovered, 3)}, false},
		{"coverage gap elsewhere", review.Review{Coverage: cov(review.CoverageUncovered, 9)}, false},
		{"issue naming it", review.Review{Issues: []review.Issue{issue("I1", review.SeverityWarn, review.CategoryMissingPrerequisite, "No metrics step", planEv(1, 1))}}, true},
		{"issue naming it, unrelated category", review.Review{Issues: []review.Issue{issue("I1", review.SeverityWarn, review.CategoryRiskSecurity, "metrics leak", planEv(1, 1))}}, false},
		{"issue naming it at the spec line", review.Review{Issues: []review.Issue{issue("I1", review.SeverityWarn, review.CategoryRiskSecurity, "metrics leak", specEv(3))}}, true},
		{"coverage citing another document", review.Review{Coverage: &review.Coverage{Requirements: []review.Requirement{{ID: "REQ-1", Status: review.CoverageUncovered,
			SpecEvidence: []review.Evidence{{Source: "context", Path: "notes.md", LineStart: 3, LineEnd: 3}}}}}}, false},
		{"spec cited by another casing", review.Review{Coverage: &review.Coverage{Requirements: []review.Requirement{{ID: "REQ-1", Status: review.CoverageUncovered,
			SpecEvidence: []review.Evidence{{Source: "context", Path: "specs/spec.md", LineStart: 3, LineEnd: 3}}}}}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if d := defectGrade(t, GradeReview(gradeCase(), Seeded, &tt.rev), "unc"); d.Found != tt.found {
				t.Errorf("found=%v, want %v", d.Found, tt.found)
			}
		})
	}
}

func TestGradeScopeAndCoverageNotes(t *testing.T) {
	rev := &review.Review{Coverage: &review.Coverage{
		OutOfScope: []review.ScopeItem{{ID: "SCOPE-1", PlanEvidence: planEv(10, 10)}},
		Requirements: []review.Requirement{
			{ID: "REQ-1", Status: review.CoveragePartial, PlanEvidence: planEv(5, 5), Note: "Alpha is vague"},
			{ID: "REQ-2", Status: review.CoveragePartial, PlanEvidence: planEv(5, 5), Note: "unrelated"},
		},
	}}
	g := GradeReview(gradeCase(), Seeded, rev)
	if d := defectGrade(t, g, "scp"); !d.Found || d.Matches[0] != "SCOPE-1" {
		t.Errorf("an out-of-scope entry near the anchor should find it: %+v", d)
	}
	if d := defectGrade(t, g, "iss"); !d.Found || len(d.Matches) != 1 || d.Matches[0] != "REQ-1" {
		t.Errorf("only the coverage note naming the defect should find it: %+v", d)
	}
}

func TestGradeVerdictsAndCounts(t *testing.T) {
	hit := issue("I1", review.SeverityCritical, review.CategoryContradiction, "x", planEv(5, 5))
	miss := issue("I2", review.SeverityInfo, review.CategoryAmbiguity, "x", planEv(1, 1))
	rev := &review.Review{
		Summary:  review.Summary{Verdict: review.VerdictNotExecutable},
		Issues:   []review.Issue{hit, miss},
		Coverage: &review.Coverage{Requirements: []review.Requirement{{ID: "R", Status: review.CoverageUncovered}}},
	}
	seeded := GradeReview(gradeCase(), Seeded, rev)
	if !seeded.ExpectedVerdict || !seeded.HasCritical || seeded.ModelIssues != 2 || seeded.MatchedIssues != 1 || seeded.UncoveredRequirements != 1 {
		t.Errorf("seeded grade: %+v", seeded)
	}
	clean := GradeReview(gradeCase(), Clean, rev)
	if clean.ExpectedVerdict || !clean.HasCritical || clean.Defects != nil || clean.ModelIssues != 0 {
		t.Errorf("a clean plan judged NOT_EXECUTABLE is a false alarm: %+v", clean)
	}
	rev.Summary.Verdict = review.VerdictWithClarifications
	if g := GradeReview(gradeCase(), Clean, rev); !g.ExpectedVerdict {
		t.Error("a clean plan not judged NOT_EXECUTABLE has the expected verdict")
	}
}
