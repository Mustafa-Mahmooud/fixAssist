package triage

import (
	"fmt"
	"strconv"
	"strings"
)

// Copy is what a founder reads about a promoted issue, in their own terms.
// It always quotes both numbers — what happened in the last hour and what is
// normal — so the claim can be checked rather than taken on trust.
type Copy struct {
	Label   string // a short badge: "Possible attack"
	Heading string // the email subject and the page heading
	Para    string // what happened, with the numbers
	Advice  string // what to do about it
}

// Wording describes a promotion. route is the issue's route (may be empty) and
// host the service that refused, for a rate limit (may be empty).
//
// It deliberately does not reuse the issue's fix prompt. For credential
// stuffing that prompt says "show a Forgot password? link", which is right for
// one person mistyping and wrong for a script trying thousands.
func Wording(reason string, s Signal, route, host string) Copy {
	where := "your app"
	if route != "" {
		where = route
	}
	now, usual := counts(s)

	switch reason {
	case ReasonCredentialStuffing:
		c := Copy{
			Label:   "Possible attack",
			Heading: "Someone is trying passwords on your sign-in page",
			Advice: "Turn on Supabase's auth rate limits and add a CAPTCHA to the sign-in form " +
				"(Authentication → Rate Limits, and Attack Protection). Don't lock accounts after a " +
				"few wrong tries: that lets whoever is doing this lock out your real customers.",
		}
		c.Para = fmt.Sprintf("%s failed on %s in the last hour, against %s normally. "+
			"Nearly all of them were wrong passwords, which usually means something automated "+
			"rather than your own visitors.", signIns(s.LastHour), where, usual)
		if s.Views > 0 {
			c.Para += fmt.Sprintf(" Over the same hour %s loaded %s.",
				where, plural(int(s.Views), "time", "times"))
		}
		// Say plainly what this can and can't see, so nobody reads silence
		// afterwards as safety.
		c.Advice += " One limit worth knowing: this only sees attempts that go through your own " +
			"page. A script calling Supabase directly never loads it, so it wouldn't show up here."
		return c

	case ReasonRateLimited:
		service, heading := host, "Your app is being rate limited"
		if service == "" {
			service = "A service your app calls"
		} else {
			heading = service + " is refusing your app's requests"
		}
		return Copy{
			Label:   "Rate limited",
			Heading: heading,
			Para: fmt.Sprintf("%s were rate limited in the last hour, against %s normally. "+
				"%s is turning requests away, so whatever depends on it is failing for your visitors.",
				plural(s.LastHour, "request", "requests"), usual, service),
			Advice: "Check the plan or quota on that service first. In the app, stop sending the " +
				"same request repeatedly: cache the answer, and when a response says to wait " +
				"(Retry-After), wait that long before trying again.",
		}

	case ReasonOverload:
		return Copy{
			Label:   "Overloaded",
			Heading: "Your app is overloaded",
			Para: fmt.Sprintf("%s failed in the last hour with a gateway error (502, 503 or 504), "+
				"against %s normally. Something behind your app is down, restarting, or too slow "+
				"to answer in time.", plural(s.LastHour, "request", "requests"), usual),
			Advice: "Check whether the service behind " + where + " is running, and look at its logs " +
				"for the same minutes. If it's a database, check the connection count: running out " +
				"of connections looks exactly like this.",
		}

	case ReasonSpike:
		c := Copy{
			Label:   "Spiking",
			Heading: "This is happening far more than usual",
			Para: fmt.Sprintf("It happened %s in the last hour on %s, against %s normally.",
				now, where, usual),
			Advice: "This is normally harmless, so it's here because of the jump, not the error " +
				"itself. Check whether anything shipped in the last hour.",
		}
		if Busier(s) {
			c.Para += " Your traffic went up about as much, so this may just be a busy hour."
			c.Advice = "Your traffic rose too, so this is probably just a busy hour. Worth a look " +
				"only if it keeps climbing after the traffic settles."
		}
		return c
	}
	return Copy{}
}

// counts renders the two numbers a promotion rests on.
func counts(s Signal) (now, usual string) {
	now = plural(s.LastHour, "time", "times")
	switch {
	case s.Baseline <= 0:
		usual = "none at all before today"
	case s.Baseline < 1:
		usual = "less than one an hour"
	default:
		usual = "about " + strconv.FormatFloat(s.Baseline, 'f', 0, 64) + " an hour"
	}
	return now, usual
}

func signIns(n int) string {
	if n == 1 {
		return "1 sign-in"
	}
	return strconv.Itoa(n) + " sign-ins"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// Name and Help are the badge and its tooltip for a triage class.
func Name(class string) string {
	switch class {
	case Expected:
		return "Expected"
	case Load:
		return "Load or limits"
	}
	return ""
}

func Help(class string) string {
	switch class {
	case Expected:
		return "Normal behaviour, like someone typing a wrong password. It's counted here, but it doesn't need your attention."
	case Load:
		return "Your app, or a service it uses, refused a request or took too long. It moves into Needs attention when it spikes or keeps happening."
	}
	return ""
}

// ReasonName and ReasonHelp are the badge and tooltip for a promotion.
func ReasonName(reason string) string {
	switch reason {
	case ReasonCredentialStuffing:
		return "Possible attack"
	case ReasonRateLimited:
		return "Rate limited"
	case ReasonOverload:
		return "Overloaded"
	case ReasonSpike:
		return "Spiking"
	}
	return ""
}

func ReasonHelp(reason string) string {
	switch reason {
	case ReasonCredentialStuffing:
		return "Far more sign-ins are failing than this page gets visitors, which usually means something automated is trying passwords."
	case ReasonRateLimited:
		return "A service your app calls is turning requests away."
	case ReasonOverload:
		return "Requests are failing with gateway errors: something behind your app is down or too slow."
	case ReasonSpike:
		return "This normally-harmless error is happening far more than usual."
	}
	return ""
}

// Summary is the one line an issue page shows under a promoted issue.
func Summary(s Signal) string {
	if s.LastHour == 0 {
		return ""
	}
	now, usual := counts(s)
	return fmt.Sprintf("%s in the last hour; normally %s.",
		strings.ToUpper(now[:1])+now[1:], usual)
}
