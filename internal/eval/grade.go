package eval

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/dshills/plancritic/internal/review"
)

// lineTolerance is how far, in lines, a cited range may sit from an
// anchor and still count as pointing at it.
const lineTolerance = 2

// Variant is which version of a case's plan was reviewed.
type Variant string

const (
	Clean  Variant = "clean"
	Seeded Variant = "seeded"
)

// uncoveredCategories are the issue categories under which a finding
// that names an unplanned requirement counts as finding it, wherever it
// points. A question about it counts too.
var uncoveredCategories = map[review.Category]bool{
	review.CategoryMissingPrerequisite:       true,
	review.CategoryTestGap:                   true,
	review.CategoryMissingAcceptanceCriteria: true,
	review.CategoryScopeCreepRisk:            true,
	review.CategoryContradiction:             true,
	review.CategoryAmbiguity:                 true,
	review.CategoryUnspecifiedInterface:      true,
	review.CategoryRiskOperations:            true,
}

// DefectGrade is how one review did on one seeded defect.
type DefectGrade struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Found    bool   `json:"found"`
	// RatedCritical is true when a matching issue was CRITICAL.
	RatedCritical bool `json:"rated_critical"`
	// Matches are the IDs of the findings and coverage entries that
	// matched the defect.
	Matches []string `json:"matches,omitempty"`
}

// Grade is the deterministic grade of one review.
type Grade struct {
	Verdict string `json:"verdict"`
	// ExpectedVerdict is true when the verdict is NOT_EXECUTABLE for a
	// seeded plan, or anything else for a clean one.
	ExpectedVerdict bool `json:"expected_verdict"`
	// HasCritical is true when the model raised any CRITICAL issue.
	HasCritical bool `json:"has_critical"`
	// UncoveredRequirements counts coverage entries marked UNCOVERED.
	UncoveredRequirements int `json:"uncovered_requirements"`
	// ModelIssues counts the model's issues (local lint findings and
	// system notices excluded); MatchedIssues counts those that matched a
	// seeded defect. Both are zero for a clean plan.
	ModelIssues   int           `json:"model_issues"`
	MatchedIssues int           `json:"matched_issues"`
	Defects       []DefectGrade `json:"defects,omitempty"`
}

type finding struct {
	id       string
	question bool
	category review.Category
	severity review.Severity
	evidence []review.Evidence
	text     string // lower case
}

// modelFindings returns the model's issues and questions. Local lint
// findings and system notices are left out: they are the same for every
// model and would only blur the comparison.
func modelFindings(rev *review.Review) []finding {
	var out []finding
	for _, is := range rev.Issues {
		if slices.Contains(is.Tags, "local") || slices.Contains(is.Tags, "system") {
			continue
		}
		out = append(out, finding{
			id: is.ID, category: is.Category, severity: is.Severity, evidence: is.Evidence,
			text: strings.ToLower(strings.Join([]string{is.Title, is.Description, is.Recommendation, is.Impact}, " ")),
		})
	}
	for _, q := range rev.Questions {
		out = append(out, finding{
			id: q.ID, question: true, severity: q.Severity, evidence: q.Evidence,
			text: strings.ToLower(q.Question + " " + q.WhyNeeded),
		})
	}
	return out
}

// GradeReview grades rev, a review of the given variant of c.
func GradeReview(c Case, v Variant, rev *review.Review) Grade {
	g := Grade{Verdict: string(rev.Summary.Verdict)}
	notExecutable := rev.Summary.Verdict == review.VerdictNotExecutable
	if v == Seeded {
		g.ExpectedVerdict = notExecutable
	} else {
		g.ExpectedVerdict = !notExecutable
	}
	findings := modelFindings(rev)
	for _, f := range findings {
		if !f.question && f.severity == review.SeverityCritical {
			g.HasCritical = true
		}
	}
	if rev.Coverage != nil {
		for _, r := range rev.Coverage.Requirements {
			if r.Status == review.CoverageUncovered {
				g.UncoveredRequirements++
			}
		}
	}
	if v != Seeded {
		return g
	}

	matched := make(map[string]bool)
	for _, d := range c.Defects {
		dg := matchDefect(d, findings, rev.Coverage)
		for _, id := range dg.Matches {
			matched[id] = true
		}
		g.Defects = append(g.Defects, dg)
	}
	for _, f := range findings {
		if f.question {
			continue
		}
		g.ModelIssues++
		if matched[f.id] {
			g.MatchedIssues++
		}
	}
	return g
}

func matchDefect(d Defect, findings []finding, cov *review.Coverage) DefectGrade {
	dg := DefectGrade{ID: d.ID, Severity: d.Severity}
	add := func(id string) {
		dg.Found = true
		if !slices.Contains(dg.Matches, id) {
			dg.Matches = append(dg.Matches, id)
		}
	}

	for _, f := range findings {
		kw := containsAny(f.text, d.Keywords)
		cat := !f.question && slices.Contains(d.Categories, string(f.category))
		var hit bool
		switch d.Kind {
		case KindIssue, KindScope:
			hit = near(f.evidence, d.PlanLines, true) && (cat || kw)
		case KindUncovered:
			hit = kw && (near(f.evidence, d.SpecLines, false) || f.question || uncoveredCategories[f.category])
		}
		if hit {
			add(f.id)
			if !f.question && f.severity == review.SeverityCritical {
				dg.RatedCritical = true
			}
		}
	}

	if cov == nil {
		return dg
	}
	switch d.Kind {
	case KindIssue:
		// A gap reported in the coverage matrix, citing the seeded line
		// and naming it, is a find too.
		for _, r := range cov.Requirements {
			if gap(r.Status) && near(r.PlanEvidence, d.PlanLines, true) && containsAny(strings.ToLower(r.Note), d.Keywords) {
				add(r.ID)
			}
		}
	case KindUncovered:
		for _, r := range cov.Requirements {
			if gap(r.Status) && near(r.SpecEvidence, d.SpecLines, false) {
				add(r.ID)
			}
		}
	case KindScope:
		for _, s := range cov.OutOfScope {
			if near(s.PlanEvidence, d.PlanLines, true) {
				add(s.ID)
			}
		}
	}
	return dg
}

func gap(s review.CoverageStatus) bool {
	return s == review.CoverageUncovered || s == review.CoveragePartial
}

// specFile is the name the eval gives every spec; a review cites it as
// context evidence with this path.
const specFile = "SPEC.md"

// near reports whether any evidence range comes within lineTolerance of
// one of lines. With plan set only plan evidence counts; otherwise only
// evidence citing the spec does.
func near(evs []review.Evidence, lines []int, plan bool) bool {
	for _, ev := range evs {
		isPlan := ev.Source == "plan"
		if isPlan != plan {
			continue
		}
		if !plan && !strings.EqualFold(filepath.Base(ev.Path), specFile) {
			continue
		}
		start, end := ev.LineStart, ev.LineEnd
		if end < start {
			end = start
		}
		for _, ln := range lines {
			if start-lineTolerance <= ln && ln <= end+lineTolerance {
				return true
			}
		}
	}
	return false
}

func containsAny(text string, keywords []string) bool {
	for _, k := range keywords {
		if strings.Contains(text, k) {
			return true
		}
	}
	return false
}
