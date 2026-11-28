// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"time"
)

// ExceptionReviewFinding is one malformed or overdue configuration-only
// governance result.
type ExceptionReviewFinding struct {
	Subject     string `json:"subject"`
	ReviewAfter string `json:"review_after"`
	BlockedBy   string `json:"blocked_by,omitempty"`
	Message     string `json:"message"`
}

type exceptionReviewResult struct {
	finding     ExceptionReviewFinding
	invalidDate bool
}

// AuditExceptionReviewDates parses and validates exception review policy
// without loading or analyzing any Go packages.
func AuditExceptionReviewDates(path string, now time.Time) ([]ExceptionReviewFinding, error) {
	config, err := LoadExceptionConfig(path)
	if err != nil {
		return nil, err
	}
	results := evaluateExceptionReviewDates(config, now)
	findings := make([]ExceptionReviewFinding, 0, len(results))
	for _, res := range results {
		findings = append(findings, res.finding)
	}
	return findings, nil
}

func evaluateExceptionReviewDates(cfg *ExceptionConfig, now time.Time) []exceptionReviewResult {
	if cfg == nil {
		return nil
	}
	var results []exceptionReviewResult
	appendResult := func(subject, reviewAfter, blockedBy string, settingsReview bool) {
		if reviewAfter == "" {
			return
		}
		reviewDate, parseErr := time.Parse("2006-01-02", reviewAfter)
		if parseErr != nil {
			results = append(results, exceptionReviewResult{
				finding: ExceptionReviewFinding{
					Subject:     subject,
					ReviewAfter: reviewAfter,
					BlockedBy:   blockedBy,
					Message:     reviewDateInvalidMessage(subject, reviewAfter, parseErr, settingsReview),
				},
				invalidDate: true,
			})
			return
		}
		if !now.After(reviewDate) {
			return
		}
		msg := reviewDateOverdueMessage(subject, reviewAfter, settingsReview)
		if blockedBy != "" {
			msg += fmt.Sprintf(" (blocked by: %s)", blockedBy)
		}
		results = append(results, exceptionReviewResult{
			finding: ExceptionReviewFinding{
				Subject:     subject,
				ReviewAfter: reviewAfter,
				BlockedBy:   blockedBy,
				Message:     msg,
			},
		})
	}
	appendResult(
		"settings.exception_review_after",
		cfg.Settings.ExceptionReviewAfter,
		cfg.Settings.ExceptionReviewBlockedBy,
		true,
	)
	for _, exception := range cfg.Exceptions {
		appendResult(exception.Pattern, exception.ReviewAfter, exception.BlockedBy, false)
	}
	return results
}

func reviewDateInvalidMessage(subject string, reviewAfter string, err error, settingsReview bool) string {
	if settingsReview {
		return fmt.Sprintf(
			"exception review %q has invalid review_after date %q: %v",
			subject, reviewAfter, err)
	}
	return fmt.Sprintf(
		"exception pattern %q has invalid review_after date %q: %v",
		subject, reviewAfter, err)
}

func reviewDateOverdueMessage(subject string, reviewAfter string, settingsReview bool) string {
	if settingsReview {
		return fmt.Sprintf("exception review %q is past its review date %s", subject, reviewAfter)
	}
	return fmt.Sprintf("exception pattern %q is past its review date %s", subject, reviewAfter)
}
