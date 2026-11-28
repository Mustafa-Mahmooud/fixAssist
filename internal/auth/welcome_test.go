package auth

import (
	"strings"
	"testing"
)

func TestWelcomeMessage(t *testing.T) {
	m := WelcomeMessage("https://app.example.com/", "new@example.com")
	if m.To != "new@example.com" || m.Subject != "Welcome to Fix Assistant" {
		t.Fatalf("to/subject: %q %q", m.To, m.Subject)
	}
	for _, want := range []string{`src="https://app.example.com/static/mascot.png"`, `href="https://app.example.com/projects"`, "Add your first app"} {
		if !strings.Contains(m.HTML, want) {
			t.Errorf("HTML missing %q", want)
		}
	}
	if !strings.Contains(m.Text, "https://app.example.com/projects") {
		t.Errorf("text missing link: %s", m.Text)
	}
}
