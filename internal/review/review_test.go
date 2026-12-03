package review

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// --- Enum validation tests ---

func TestVerdictValid(t *testing.T) {
	valid := []Verdict{VerdictExecutable, VerdictWithClarifications, VerdictNotExecutable}
	for _, v := range valid {
		if !v.Valid() {
			t.Errorf("expected %q to be valid", v)
		}
	}
	if Verdict("INVALID").Valid() {
		t.Error("expected INVALID verdict to be invalid")
	}
}

func TestSeverityValid(t *testing.T) {
	valid := []Severity{SeverityInfo, SeverityWarn, SeverityCritical}
	for _, s := range valid {
		if !s.Valid() {
			t.Errorf("expected %q to be valid", s)
		}
	}
	if Severity("HIGH").Valid() {
		t.Error("expected HIGH severity to be invalid")
	}
}

func TestCategoryValid(t *testing.T) {
	valid := []Category{
		CategoryContradiction, CategoryAmbiguity, CategoryMissingPrerequisite,
		CategoryMissingAcceptanceCriteria, CategoryRiskSecurity, CategoryRiskData,
		CategoryRiskOperations, CategoryTestGap, CategoryScopeCreepRisk,
		CategoryUnrealisticStep, CategoryOrderingDependency,
		CategoryUnspecifiedInterface, CategoryNonDeterminism,
	}
	for _, c := range valid {
		if !c.Valid() {
			t.Errorf("expected %q to be valid", c)
		}
	}
	if Category("UNKNOWN").Valid() {
		t.Error("expected UNKNOWN category to be invalid")
	}
}

func TestPatchTypeValid(t *testing.T) {
	if !PatchTypePlanTextEdit.Valid() {
		t.Error("expected PLAN_TEXT_EDIT to be valid")
	}
	if PatchType("OTHER").Valid() {
		t.Error("expected OTHER patch type to be invalid")
	}
}

func TestCheckStatusValid(t *testing.T) {
	for _, cs := range []CheckStatus{CheckStatusPass, CheckStatusFail, CheckStatusNA} {
		if !cs.Valid() {
			t.Errorf("expected %q to be valid", cs)
		}
	}
	if CheckStatus("MAYBE").Valid() {
		t.Error("expected MAYBE to be invalid")
	}
}

// --- Score tests ---

func TestComputeScore(t *testing.T) {
	tests := []struct {
		name   string
		issues []Issue
		want   int
	}{
		{"empty", nil, 100},
		{"one critical", []Issue{{Severity: SeverityCritical}}, 80},
		{"one warn", []Issue{{Severity: SeverityWarn}}, 93},
		{"one info", []Issue{{Severity: SeverityInfo}}, 98},
		{"mixed", []Issue{
			{Severity: SeverityCritical},
			{Severity: SeverityCritical},
			{Severity: SeverityWarn},
			{Severity: SeverityInfo},
		}, 51},
		{"clamp at zero", []Issue{
			{Severity: SeverityCritical}, {Severity: SeverityCritical},
			{Severity: SeverityCritical}, {Severity: SeverityCritical},
			{Severity: SeverityCritical}, {Severity: SeverityCritical},
		}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ComputeScore(tt.issues)
			if got != tt.want {
				t.Errorf("ComputeScore() = %d, want %d", got, tt.want)
			}
		})
	}
}

// --- Sort tests ---

func TestSortIssues(t *testing.T) {
	issues := []Issue{
		{ID: "1", Severity: SeverityInfo, Evidence: []Evidence{{LineStart: 10}}},
		{ID: "2", Severity: SeverityCritical, Evidence: []Evidence{{LineStart: 50}}},
		{ID: "3", Severity: SeverityWarn, Evidence: []Evidence{{LineStart: 5}}},
		{ID: "4", Severity: SeverityCritical, Evidence: []Evidence{{LineStart: 20}}},
		{ID: "5", Severity: SeverityWarn, Evidence: []Evidence{}},
	}

	SortIssues(issues)

	expected := []string{"4", "2", "5", "3", "1"}
	for i, id := range expected {
		if issues[i].ID != id {
			t.Errorf("position %d: got ID %s, want %s", i, issues[i].ID, id)
		}
	}
}

func TestSortQuestions(t *testing.T) {
	questions := []Question{
		{ID: "Q1", Severity: SeverityInfo, Evidence: []Evidence{{LineStart: 10}}},
		{ID: "Q2", Severity: SeverityCritical, Evidence: []Evidence{{LineStart: 5}}},
		{ID: "Q3", Severity: SeverityWarn, Evidence: []Evidence{{LineStart: 1}}},
	}

	SortQuestions(questions)

	expected := []string{"Q2", "Q3", "Q1"}
	for i, id := range expected {
		if questions[i].ID != id {
			t.Errorf("position %d: got ID %s, want %s", i, questions[i].ID, id)
		}
	}
}

// --- Summary tests ---

func TestComputeSummary(t *testing.T) {
	tests := []struct {
		name    string
		issues  []Issue
		verdict Verdict
	}{
		{"no issues", nil, VerdictExecutable},
		{"warn only", []Issue{{Severity: SeverityWarn}}, VerdictWithClarifications},
		{"critical non-blocking", []Issue{{Severity: SeverityCritical, Blocking: false}}, VerdictWithClarifications},
		{"critical blocking", []Issue{{Severity: SeverityCritical, Blocking: true}}, VerdictNotExecutable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := ComputeSummary(tt.issues)
			if s.Verdict != tt.verdict {
				t.Errorf("verdict = %s, want %s", s.Verdict, tt.verdict)
			}
		})
	}
}

// --- Truncate tests ---

func truncFixture(n int, sev Severity) []Issue {
	out := make([]Issue, n)
	for i := range out {
		out[i] = Issue{ID: fmt.Sprintf("ISSUE-%04d", i+1), Severity: sev, Category: CategoryAmbiguity,
			Evidence: []Evidence{{Source: "plan", LineStart: i + 2, LineEnd: i + 2}}}
	}
	return out
}

func findNotice(r *Review) (Issue, int) {
	for i, iss := range r.Issues {
		if iss.ID == TruncationID {
			return iss, i
		}
	}
	return Issue{}, -1
}

func TestTruncateUnderLimitsAddsNothing(t *testing.T) {
	r := &Review{Issues: truncFixture(5, SeverityWarn), Questions: make([]Question, 3)}
	if Truncate(r, 50, 20, TruncateContext{}) || len(r.Issues) != 5 || len(r.Questions) != 3 {
		t.Errorf("under the limits nothing should change: %d issues", len(r.Issues))
	}
	// Exactly at the cap is not over it: no finding is dropped for a notice.
	r = &Review{Issues: truncFixture(50, SeverityWarn)}
	if Truncate(r, 50, 20, TruncateContext{}) || len(r.Issues) != 50 {
		t.Errorf("exactly 50 issues must be returned unchanged, got %d", len(r.Issues))
	}
	if _, i := findNotice(r); i >= 0 {
		t.Error("no notice when nothing was left out")
	}
}

func TestTruncateModelOmittedFindings(t *testing.T) {
	// The bug: a model that obeys the prompt's caps never sends more
	// than them, so the CLI only learns about dropped findings from the
	// model's own count.
	r := &Review{Issues: truncFixture(10, SeverityWarn)}
	tc := TruncateContext{OmittedByModel: 7, PlanPath: "PLAN.md", PlanFirstLine: "# The Plan"}
	if !Truncate(r, 50, 20, tc) {
		t.Fatal("a model-reported omission must produce a notice")
	}
	n, _ := findNotice(r)
	if len(r.Issues) != 11 || n.ID == "" {
		t.Fatalf("all 10 findings kept plus the notice, got %d", len(r.Issues))
	}
	if !strings.Contains(n.Description, "reported 7 further finding(s)") {
		t.Errorf("notice should state the model's count: %q", n.Description)
	}
	ev := n.Evidence[0]
	if ev.Path != "PLAN.md" || ev.LineStart != 1 || ev.Quote != "# The Plan" {
		t.Errorf("notice must cite the real first line, got %+v", ev)
	}
	if !reflect.DeepEqual(n.Tags, []string{"system", "truncated"}) {
		t.Errorf("tags = %v", n.Tags)
	}
}

func TestTruncateCLICutAndSortOrder(t *testing.T) {
	issues := append(truncFixture(40, SeverityWarn), truncFixture(20, SeverityInfo)...)
	r := &Review{Issues: issues, Questions: make([]Question, 25)}
	tc := TruncateContext{OmittedByModel: 3, PlanPath: "PLAN.md", PlanFirstLine: "x"}
	Truncate(r, 50, 20, tc)
	if len(r.Issues) != 50 || len(r.Questions) != 20 {
		t.Fatalf("got %d issues, %d questions", len(r.Issues), len(r.Questions))
	}
	n, pos := findNotice(r)
	if !strings.Contains(n.Description, "11 issue(s) and 5 question(s)") || !strings.Contains(n.Description, "reported 3 further") {
		t.Errorf("notice should state both what the CLI cut and what the model omitted: %q", n.Description)
	}
	// A WARN citing line 1 sorts first among the WARNs, never after INFO.
	if pos != 0 {
		t.Errorf("notice should sort to position 0 (first WARN, line 1), got %d", pos)
	}
	for i := 1; i < len(r.Issues); i++ {
		if r.Issues[i-1].Severity.Order() > r.Issues[i].Severity.Order() {
			t.Fatalf("issues out of severity order at %d", i)
		}
	}
}

func TestTruncateQuestionsOnly(t *testing.T) {
	r := &Review{Issues: truncFixture(50, SeverityWarn), Questions: make([]Question, 25)}
	Truncate(r, 50, 20, TruncateContext{})
	if len(r.Issues) != 50 || len(r.Questions) != 20 {
		t.Errorf("question overflow with a full issue list: still 50 issues (49 + notice), got %d", len(r.Issues))
	}
	if n, _ := findNotice(r); !strings.Contains(n.Description, "1 issue(s) and 5 question(s)") {
		t.Errorf("the issue displaced by the notice is counted: %q", n.Description)
	}
}
