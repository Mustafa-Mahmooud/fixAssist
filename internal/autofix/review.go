package autofix

// The safety verdict on a pull request (docs/autonomous-autofix-fdr.md,
// slice 3). It replaces the person reading the diff only when every check
// holds:
//
//   - the daemon's hard limits on the diff found nothing (size, dependency
//     files, network calls or URLs, environment reads, code execution,
//     hard-coded credentials);
//   - an independent reviewer that saw only the diff approved it;
//   - the founder's test command ran and passed, and the base branch
//     requires status checks;
//   - no changed file is on the project's risky paths.
//
// Otherwise the verdict is "needs_person", with the reasons. Until slice 5
// nothing merges on the verdict alone: a person approves every merge.

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourname/fixassist/internal/store/db"
)

// Verdicts (autofix_runs.review_status). "" means not reviewed: a daemon
// before 0.6.0 opened the pull request.
const (
	ReviewPassed      = "passed"
	ReviewNeedsPerson = "needs_person"
)

// Review is what the daemon reports with the pull request.
type Review struct {
	Reviewed bool     `json:"reviewed"` // the diff-only reviewer ran and answered
	Approved bool     `json:"approved"`
	Reason   string   `json:"reason"`   // the reviewer's reason, or why it didn't review
	Findings []string `json:"findings"` // the hard limits the diff broke
	Added    int      `json:"added"`
	Removed  int      `json:"removed"`
	Tested   bool     `json:"tested"` // the founder's test command ran and passed
	// TestsSkipped: why the daemon didn't run the test command (the change
	// adds something that shouldn't run before a person reads it).
	TestsSkipped string `json:"tests_skipped"`
}

const (
	maxNote  = 300
	maxNotes = 20
)

// Verdict combines the daemon's review with what the server knows: the
// project's risky paths and whether the branch requires checks. notes is
// never nil (the column is NOT NULL).
func Verdict(r *Review, files, risky []string, requiredChecks bool) (status string, notes []string) {
	notes = []string{}
	if r == nil {
		return "", notes
	}
	add := func(format string, a ...any) {
		if len(notes) < maxNotes {
			notes = append(notes, clip(fmt.Sprintf(format, a...), maxNote))
		}
	}
	for _, f := range r.Findings {
		if f = strings.TrimSpace(f); f != "" {
			add("%s", f)
		}
	}
	if hits := RiskyFiles(risky, files); len(hits) > 0 {
		if len(hits) > 5 {
			hits = append(hits[:5], "…")
		}
		add("Changes code on your risky paths: %s.", strings.Join(hits, ", "))
	}
	switch reason := strings.TrimSpace(r.Reason); {
	case !r.Reviewed && reason == "":
		add("No independent review.")
	case !r.Reviewed:
		add("No independent review: %s", reason)
	case !r.Approved && reason == "":
		add("The independent reviewer didn't approve it.")
	case !r.Approved:
		add("The independent reviewer didn't approve it: %s", reason)
	}
	switch skipped := strings.TrimSpace(r.TestsSkipped); {
	case r.Tested:
	case skipped != "":
		add("The tests weren't run: %s.", strings.TrimSuffix(skipped, "."))
	default:
		add("No test command ran before the push (set one with fixassist add --test).")
	}
	if !requiredChecks {
		add("The branch doesn't require status checks, so nothing checks the change on GitHub.")
	}
	if len(notes) > 0 {
		return ReviewNeedsPerson, notes
	}
	return ReviewPassed, notes
}

// RiskyFiles lists the files that match a risky-path pattern. A pattern
// without "/" matches any path segment (like .gitignore): "*auth*" matches
// src/auth/login.ts and lib/authorize.py. With "/", it matches the whole
// path, where "**" spans directories. Matching ignores case.
func RiskyFiles(patterns, files []string) []string {
	var out []string
	for _, f := range files {
		p := strings.ToLower(strings.TrimPrefix(strings.ReplaceAll(f, "\\", "/"), "./"))
		for _, pat := range patterns {
			if riskyMatch(strings.ToLower(strings.TrimSpace(pat)), p) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

func riskyMatch(pat, file string) bool {
	if pat == "" {
		return false
	}
	if !strings.Contains(pat, "/") {
		for _, seg := range strings.Split(file, "/") {
			if ok, _ := path.Match(pat, seg); ok {
				return true
			}
		}
		return false
	}
	re, err := globRegexp(pat)
	return err == nil && re.MatchString(file)
}

// globRegexp turns a path glob into a regexp: "**/" is any directories,
// "**" anything, "*" anything within a segment, "?" one character.
func globRegexp(pat string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pat); i++ {
		switch c := pat[i]; {
		case strings.HasPrefix(pat[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(pat[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// Risky-path limits.
const (
	MaxRiskyPaths   = 50
	MaxRiskyPattern = 100
)

// ErrBadRiskyPaths is a risky-path list auto-fix won't use.
var ErrBadRiskyPaths = errors.New("risky paths: one pattern per line, at most 50, each at most 100 characters (like *auth* or src/payments/**)")

// ParseRiskyPaths reads the Setup page's list: one pattern per line; blank
// lines and lines starting with # are skipped, duplicates dropped.
func ParseRiskyPaths(text string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") || seen[l] {
			continue
		}
		if len(l) > MaxRiskyPattern {
			return nil, ErrBadRiskyPaths
		}
		if strings.Contains(l, "/") {
			if _, err := globRegexp(strings.ToLower(l)); err != nil {
				return nil, ErrBadRiskyPaths
			}
		} else if _, err := path.Match(l, ""); err != nil {
			return nil, ErrBadRiskyPaths
		}
		seen[l] = true
		out = append(out, l)
	}
	if len(out) > MaxRiskyPaths {
		return nil, ErrBadRiskyPaths
	}
	return out, nil
}

// SetRiskyPaths saves the project's risky paths from the Setup page.
func SetRiskyPaths(ctx context.Context, pool *pgxpool.Pool, projectID int64, text string) error {
	paths, err := ParseRiskyPaths(text)
	if err != nil {
		return err
	}
	return db.New(pool).SetProjectAutofixRiskyPaths(ctx, db.SetProjectAutofixRiskyPathsParams{ID: projectID, Paths: paths})
}
