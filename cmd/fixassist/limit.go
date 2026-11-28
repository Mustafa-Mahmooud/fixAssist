package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Claude Code names the reset time's zone ("Africa/Cairo"); Windows has no zone files
)

// When Claude Code is out of usage, the run waits for the reset and tries
// again instead of failing: the founder would only press "Try again" later.
const (
	limitGrace    = 2 * time.Minute  // after the reset time, before trying again
	limitUnknown  = 30 * time.Minute // when the message has no reset time
	limitMaxWait  = 6 * time.Hour    // longer (a weekly limit): fail and say when
	limitMaxTries = 3                // limits hit in one run before giving up
)

// errUsageLimit is Claude Code saying the account is out of usage. until is
// when it resets, or zero if the message doesn't say.
type errUsageLimit struct {
	msg   string
	until time.Time
}

func (e errUsageLimit) Error() string { return "Claude Code is out of usage: " + e.msg }

// usageLimit reads a `claude -p --output-format json` answer that is a
// usage or rate limit.
func usageLimit(out []byte, now time.Time) (errUsageLimit, bool) {
	var r struct {
		Result       string `json:"result"`
		IsError      bool   `json:"is_error"`
		Status       int    `json:"api_error_status"`
		APIError     string `json:"api_error"`
		APIErrorType string `json:"api_error_type"`
	}
	if json.Unmarshal(bytes.TrimSpace(out), &r) != nil || !r.IsError {
		return errUsageLimit{}, false
	}
	if r.Status != 429 && r.APIError != "usage_limit_reached" && r.APIErrorType != "rate_limit_error" {
		return errUsageLimit{}, false
	}
	msg := clip(strings.TrimSpace(r.Result), 300)
	if msg == "" {
		msg = "usage limit reached"
	}
	return errUsageLimit{msg: msg, until: resetTime(msg, now)}, true
}

// "resets 6:20pm (Africa/Cairo)", "resets 6pm", "resets Dec 3, 6pm (UTC)".
var resetRE = regexp.MustCompile(`(?i)resets\s+(?:([a-z]{3})[a-z]*\s+(\d{1,2}),?\s+(?:at\s+)?)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)(?:\s*\(([^)]+)\))?`)

// resetTime is the next moment the message's reset time names, or zero.
func resetTime(msg string, now time.Time) time.Time {
	m := resetRE.FindStringSubmatch(msg)
	if m == nil {
		return time.Time{}
	}
	loc := now.Location()
	if m[6] != "" {
		if l, err := time.LoadLocation(strings.TrimSpace(m[6])); err == nil {
			loc = l
		}
	}
	hour, _ := strconv.Atoi(m[3])
	min, _ := strconv.Atoi(m[4])
	if hour < 1 || hour > 12 || min > 59 {
		return time.Time{}
	}
	hour %= 12
	if strings.EqualFold(m[5], "pm") {
		hour += 12
	}
	n := now.In(loc)
	if m[1] != "" {
		mon, err := time.Parse("Jan", strings.ToUpper(m[1][:1])+strings.ToLower(m[1][1:]))
		day, _ := strconv.Atoi(m[2])
		if err != nil || day < 1 || day > 31 {
			return time.Time{}
		}
		t := time.Date(n.Year(), mon.Month(), day, hour, min, 0, 0, loc)
		if !t.After(now) {
			t = t.AddDate(1, 0, 0)
		}
		return t
	}
	t := time.Date(n.Year(), n.Month(), n.Day(), hour, min, 0, 0, loc)
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// agentWaiting is agent, but a usage limit pauses the run until the limit
// resets and then starts the agent again (the heartbeat keeps the run's
// lease meanwhile). A limit too far away fails the run, saying when.
func (w *worker) agentWaiting(ctx context.Context, t *Task, dir string) (string, error) {
	for try := 1; ; try++ {
		summary, err := w.agent(ctx, dir, t.Prompt)
		var lim errUsageLimit
		if !errors.As(err, &lim) {
			return summary, err
		}
		now := time.Now()
		wait := limitUnknown
		if !lim.until.IsZero() {
			wait = lim.until.Sub(now) + limitGrace
		}
		if try >= limitMaxTries || wait > limitMaxWait {
			return "", fmt.Errorf("Claude Code is out of usage (%s). Try again once it resets.", lim.msg)
		}
		at := now.Add(wait)
		w.logf("run %d: Claude Code is out of usage (%s); trying again at %s", t.RunID, lim.msg, at.Format("15:04"))
		w.report(t, Event{Event: "note", Message: fmt.Sprintf("Claude Code is out of usage (%s). Auto-fix waits and tries again by itself at %s, your computer's time.", lim.msg, at.Format("3:04pm"))})
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
		// Start over from a clean worktree in case the agent got partway.
		_, _ = git(ctx, dir, "reset", "--hard")
		_, _ = git(ctx, dir, "clean", "-fd")
	}
}
