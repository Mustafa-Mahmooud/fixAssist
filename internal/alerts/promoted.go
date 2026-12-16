package alerts

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/yourname/fixassist/internal/store/db"
	"github.com/yourname/fixassist/internal/triage"
)

// CheckPromoted emails the founder about an expected error that spiked:
// credential stuffing on the sign-in page, a service refusing requests, an
// overloaded app.
//
// It is separate from CheckInstant rather than a branch inside it, because
// an instant alert is built entirely out of the issue's suggestion and
// neither half of that fits here. A promoted issue may have no suggestion at
// all (nothing below the two-people threshold is explained), and where there
// is one its advice is written for the everyday case: for a wrong password
// auth.invalid_credentials says "show a Forgot password? link", which is the
// right fix for one person's typo and useless against a script trying
// thousands. The wording comes from internal/triage instead, and always
// quotes both what happened and what is normal.
func (n *Notifier) CheckPromoted(ctx context.Context, issueID int64) (InstantResult, error) {
	q := db.New(n.Pool)
	is, err := q.GetIssueTriage(ctx, issueID)
	if err != nil {
		return "", err
	}
	if is.PromotedReason == "" {
		return SkipExpected, nil
	}
	if is.Status == "ignored" || is.Status == "fixed" {
		return SkipIgnored, nil
	}

	sig := triage.Signal{
		Class: is.Triage, Key: is.TriageKey,
		LastHour: int(is.PromotedEvents), Baseline: is.PromotedBaseline,
	}
	route := is.Route.String
	// No host: issue titles are built from RouteTemplate, which drops it, and
	// guessing at a dotted word in the title mails nonsense like "1.5 is
	// refusing your app's requests". triage.Wording says "a service your app
	// calls" instead, and the fix prompt below names it properly.
	c := triage.Wording(is.PromotedReason, sig, route, "")
	if c.Heading == "" {
		return "", fmt.Errorf("no wording for promotion %q", is.PromotedReason)
	}

	link := fmt.Sprintf("%s/projects/%d/issues/%d", strings.TrimRight(n.BaseURL, "/"), is.ProjectID, is.ID)
	subject := fmt.Sprintf("[%s] %s", is.ProjectName, c.Heading)

	e := Email{
		Preheader: c.Para,
		Label:     c.Label,
		Tone:      "bad",
		Heading:   c.Heading,
		Paras:     []string{c.Para, c.Advice},
		Buttons:   []Button{{"See what's happening", link}},
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s\n", c.Para, c.Advice)

	// A fix prompt helps for a failing or throttled service, where the advice
	// really is "look at what's behind this path". It does not help against an
	// attack, where the app isn't what's broken.
	if is.PromotedReason != triage.ReasonCredentialStuffing {
		if s, err := q.LatestSuggestion(ctx, issueID); err == nil {
			prompt := n.Prompt(is.TargetAgent, s)
			e.CodeLabel = "If you want your AI tool to look at it: paste this into " + agentName(is.TargetAgent) + ":"
			e.Code = prompt
			fmt.Fprintf(&b, "\nPaste this into %s:\n\n----------\n%s\n----------\n", agentName(is.TargetAgent), prompt)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
	}
	fmt.Fprintf(&b, "\nDetails: %s\n", link)

	return n.sendCapped(ctx, q, is.ProjectID, is.ID, n.now().UTC(), subject, b.String(), RenderHTML(e))
}
