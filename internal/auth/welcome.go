package auth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/yourname/fixassist/internal/alerts"
)

// welcomeTimeout bounds how long a first sign-in waits on the email
// provider; the welcome is a nicety and must never block or fail sign-up.
const welcomeTimeout = 5 * time.Second

// sendWelcome emails a new account once, right after it is created. Errors
// are ignored: the person is already signed in and the dashboard shows the
// same next steps.
func (s *Service) sendWelcome(ctx context.Context, email string) {
	if s.Sender == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), welcomeTimeout)
	defer cancel()
	_ = s.Sender.Send(ctx, WelcomeMessage(s.BaseURL, email))
}

// WelcomeMessage is the email a new account receives.
func WelcomeMessage(baseURL, email string) alerts.Message {
	base := strings.TrimRight(baseURL, "/")
	apps := base + "/projects"
	return alerts.Message{
		To:      email,
		Subject: "Welcome to Fix Assistant",
		Text: fmt.Sprintf(`Welcome to Fix Assistant!

Here's how it works:

1. Add your app and paste one small snippet into it.
2. When a visitor hits an error, we explain it in plain language.
3. You get a ready-made fix to paste into your AI builder, or we open the fix for you.

Add your first app: %s

Stuck? Each app's Setup page walks you through it step by step.
`, apps),
		HTML: alerts.RenderHTML(alerts.Email{
			Preheader: "Add your app in a couple of minutes. We'll explain every error and hand you the fix.",
			Image:     base + "/static/mascot.png",
			ImageAlt:  "Rivet, the Fix Assistant handyman, waving",
			Heading:   "Welcome to Fix Assistant!",
			Paras: []string{
				"Your account is ready. I'm Rivet, your fixer. From now on, when something breaks in your app, you'll hear about it in plain language, with the fix included.",
			},
			Items: []alerts.Item{
				{Title: "1. Add your app", Meta: "Paste one small snippet into it. It takes a couple of minutes."},
				{Title: "2. We watch for errors", Meta: "When a visitor hits a problem, we explain what happened and why."},
				{Title: "3. You get the fix", Meta: "Paste the ready-made fix into your AI builder, or let auto-fix open it for you."},
			},
			Buttons: []alerts.Button{{Label: "Add your first app", URL: apps}},
			Note:    "Stuck? Each app's Setup page walks you through it step by step.",
			Footer:  "Sent to " + email + " because you just created a Fix Assistant account.",
		}),
	}
}
