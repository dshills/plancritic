package review

import (
	"fmt"
	"strings"
)

const (
	DefaultMaxIssues    = 50
	DefaultMaxQuestions = 20
)

// TruncationID is the reserved ID of the notice Truncate adds.
const TruncationID = "ISSUE-TRUNC"

// TruncateContext carries what Truncate needs beyond the review itself.
type TruncateContext struct {
	// OmittedByModel is how many findings the model reported leaving out
	// to stay within the limits it was given (summary.omitted_findings).
	// The prompt states the same limits the CLI enforces, so a model that
	// obeys them never sends more than the caps, and this count is the
	// only way the CLI learns that findings were dropped.
	OmittedByModel int
	// PlanPath and PlanFirstLine give the notice a real citation: the
	// output schema requires evidence, and the notice cites line 1 with
	// its actual text rather than an invented location.
	PlanPath      string
	PlanFirstLine string
}

// Truncate caps issues and questions to the given limits and, when
// anything was left out, adds one WARN notice saying so. Findings can be
// left out in two places: the model omitting them to respect the limits
// in its prompt (tc.OmittedByModel), and the CLI cutting a list that
// still exceeds its cap here. The notice counts toward maxIssues, so the
// final list never exceeds the cap, and issues are re-sorted so it sits
// where the normal severity-then-line rule puts it. Nothing is added
// when nothing was left out, so a review of exactly maxIssues issues is
// returned unchanged. It returns whether the notice was added.
func Truncate(r *Review, maxIssues, maxQuestions int, tc TruncateContext) bool {
	if maxIssues <= 0 {
		maxIssues = DefaultMaxIssues
	}
	if maxQuestions <= 0 {
		maxQuestions = DefaultMaxQuestions
	}

	droppedQuestions := 0
	if len(r.Questions) > maxQuestions {
		droppedQuestions = len(r.Questions) - maxQuestions
		r.Questions = r.Questions[:maxQuestions]
	}
	issuesOver := len(r.Issues) > maxIssues
	if !issuesOver && droppedQuestions == 0 && tc.OmittedByModel <= 0 {
		return false
	}

	// Room for the notice: keep at most maxIssues-1 findings.
	droppedIssues := 0
	if len(r.Issues) > maxIssues-1 {
		droppedIssues = len(r.Issues) - (maxIssues - 1)
		r.Issues = r.Issues[:maxIssues-1]
	}

	r.Issues = append(r.Issues, truncationNotice(droppedIssues, droppedQuestions, tc))
	SortIssues(r.Issues)
	return true
}

func truncationNotice(droppedIssues, droppedQuestions int, tc TruncateContext) Issue {
	var parts []string
	if droppedIssues > 0 {
		parts = append(parts, fmt.Sprintf("%d issue(s)", droppedIssues))
	}
	if droppedQuestions > 0 {
		parts = append(parts, fmt.Sprintf("%d question(s)", droppedQuestions))
	}
	var desc strings.Builder
	if len(parts) > 0 {
		fmt.Fprintf(&desc, "%s beyond the configured limits were cut from this output. ", strings.Join(parts, " and "))
	}
	if tc.OmittedByModel > 0 {
		fmt.Fprintf(&desc, "The model reported %d further finding(s) it left out to stay within the limits. ", tc.OmittedByModel)
	}
	desc.WriteString("The findings shown are the most severe ones. This is a notice about the output, not a defect at the cited line.")

	return Issue{
		ID:             TruncationID,
		Severity:       SeverityWarn,
		Category:       CategoryAmbiguity,
		Title:          "Output truncated; increase limits",
		Description:    desc.String(),
		Impact:         "The review understates the number of findings.",
		Recommendation: "Re-run with higher --max-issues and --max-questions to see everything.",
		Evidence: []Evidence{
			{Source: "plan", Path: tc.PlanPath, LineStart: 1, LineEnd: 1, Quote: tc.PlanFirstLine},
		},
		Tags: []string{"system", "truncated"},
	}
}
