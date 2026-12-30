package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

// Keep calendar rules in wall time so recurring tasks follow the chosen zone.
type scheduleSpec struct {
	Kind   string `json:"kind"`
	Repeat string `json:"repeat"`
	At     string `json:"at"`
	Zone   string `json:"zone"`
	Body   string `json:"body"`
	Until  string `json:"until"`
}
type scheduledTask struct {
	Baseline              string
	ID                    int
	Account, Group, Model string
	Room                  int64
	Spec                  scheduleSpec
	Next, End, Retry      time.Time
	Paused, Matched       bool
	Pending, MessageID    string
	Failures              int
}

func localZone() string {
	// A service may override the machine zone, especially on a headless host.
	if zone, ok := os.LookupEnv("TZ"); ok {
		if zone == "" {
			return "UTC"
		}
		if _, err := time.LoadLocation(zone); err == nil {
			return zone
		}
		return "Local"
	}
	if link, err := os.Readlink("/etc/localtime"); err == nil {
		if _, zone, ok := strings.Cut(link, "zoneinfo/"); ok {
			if _, err := time.LoadLocation(zone); err == nil {
				return zone
			}
		}
	}
	return "Local"
}
func (s scheduleSpec) location() (*time.Location, error) {
	if s.Zone == "" {
		return time.Local, nil
	}
	return time.LoadLocation(s.Zone)
}

var intervalRule = regexp.MustCompile(`^every ([1-9][0-9]{0,5}) minutes$`)

func (s scheduleSpec) interval() time.Duration {
	if m := intervalRule.FindStringSubmatch(s.Repeat); m != nil {
		n, _ := strconv.Atoi(m[1])
		return time.Duration(n) * time.Minute
	}
	return 0
}
func wallDate(day time.Time, clock string) (time.Time, error) {
	stamp := day.Format("2006-01-02") + " " + clock
	t, err := time.ParseInLocation("2006-01-02 15:04", stamp, day.Location())
	if err != nil || t.Format("2006-01-02 15:04") != stamp {
		return time.Time{}, errors.New("invalid local time")
	}
	return t, nil
}
func (s scheduleSpec) nextWall(after time.Time, loc *time.Location) time.Time {
	start, err := time.ParseInLocation("2006-01-02 15:04", s.At, loc)
	if err != nil {
		return time.Time{}
	}
	day := after.In(loc)
	if day.Before(start) {
		day = start
	}
	day = time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, loc)
	for n := 0; n < 70; n++ {
		date := day.AddDate(0, 0, n)
		switch s.Repeat {
		case "daily":
		case "weekdays":
			if date.Weekday() == time.Saturday || date.Weekday() == time.Sunday {
				continue
			}
		case "weekly":
			if date.Weekday() != start.Weekday() {
				continue
			}
		case "monthly":
			if date.Day() != start.Day() {
				continue
			}
		default:
			return time.Time{}
		}
		t, err := wallDate(date, start.Format("15:04"))
		if err == nil && t.After(after) && !t.Before(start) {
			return t
		}
	}
	return time.Time{}
}
func (t scheduledTask) following(now time.Time) time.Time {
	if t.Spec.Repeat == "once" {
		return time.Time{}
	}
	var next time.Time
	if delta := t.Spec.interval(); delta > 0 {
		next = t.Next
		if !next.After(now) {
			next = next.Add((now.Sub(next)/delta + 1) * delta)
		}
	} else if loc, err := t.Spec.location(); err == nil {
		next = t.Spec.nextWall(now, loc)
	}
	if !t.End.IsZero() && next.After(t.End) {
		return time.Time{}
	}
	return next.UTC()
}
func buildSchedule(s scheduleSpec, now time.Time) (scheduledTask, string) {
	var t scheduledTask
	s.Body = strings.TrimSpace(s.Body)
	if s.Body == "" || len([]rune(s.Body)) > 1200 {
		return t, "What should the task say or check? Keep it under 1,200 characters."
	}
	switch s.Kind {
	case "reminder", "briefing", "watch", "prompt", "monitor":
	default:
		return t, "Would you like a reminder, a written response, a web briefing or a conditional web alert?"
	}
	if s.Zone == "" || s.Zone == "local" {
		s.Zone = localZone()
	}
	loc, err := s.location()
	if err != nil {
		return t, "I couldn’t identify the time zone. Try a city such as Lisbon or New York."
	}
	now = now.In(loc)
	if s.Kind == "monitor" && s.Repeat == "once" {
		return t, "How often should I check for changes? Choose a recurring interval of at least 15 minutes."
	}
	delta := s.interval()
	switch s.Repeat {
	case "once", "daily", "weekdays", "weekly", "monthly":
	default:
		if delta < time.Minute || delta > 365*24*time.Hour {
			return t, "Please give a one-time, daily, weekday, weekly, monthly or fixed-interval schedule."
		}
		if s.Kind != "reminder" && delta < 15*time.Minute {
			return t, "For recurring model or web tasks, choose at least 15 minutes between runs."
		}
	}
	var at time.Time
	switch {
	case strings.HasPrefix(s.At, "+"):
		delay, e := time.ParseDuration(strings.TrimPrefix(s.At, "+"))
		if e != nil || delay < time.Second || delay > 366*24*time.Hour || (s.Repeat != "once" && delta == 0) {
			return t, "Please specify a valid future date or delay."
		}
		at = now.Add(delay).Truncate(time.Second)
	case s.At == "" && delta > 0:
		at = now.Add(delta).Truncate(time.Second)
	case len(s.At) == 5:
		if s.Repeat == "weekly" || s.Repeat == "monthly" {
			return t, "Which date should the schedule start on?"
		}
		at, err = wallDate(now, s.At)
		if err == nil && !at.After(now) {
			at, err = wallDate(now.AddDate(0, 0, 1), s.At)
		}
	default:
		at, err = time.ParseInLocation("2006-01-02 15:04", s.At, loc)
		if err == nil && at.Format("2006-01-02 15:04") != s.At {
			err = errors.New("invalid clock")
		}
	}
	if err != nil || at.IsZero() {
		return t, "Please specify an exact time and date. That time may not exist because the clocks change."
	}
	if !at.After(now) {
		return t, "That time has passed. What future time should I use?"
	}
	if delta == 0 && s.Repeat != "once" {
		s.At = at.Format("2006-01-02 15:04")
		at = s.nextWall(now, loc)
		if at.IsZero() {
			return t, "I couldn’t find a matching future date."
		}
	}
	if s.Until != "" {
		end, e := time.ParseInLocation("2006-01-02 15:04", s.Until, loc)
		if e != nil || end.Format("2006-01-02 15:04") != s.Until || end.Before(at) {
			return t, "The end time needs to fall after the first run."
		}
		t.End = end.UTC()
	}
	t.Spec = s
	t.Next = at.UTC()
	return t, ""
}
func (t scheduledTask) description() string {
	loc, err := t.Spec.location()
	if err != nil {
		loc = time.UTC
	}
	status := "next " + t.Next.In(loc).Format("Mon Jan 2 2006 15:04:05 MST")
	if t.Paused {
		status = "paused"
	} else if t.Pending != "" {
		status = "waiting for delivery"
	}
	if !t.End.IsZero() {
		status += " · until " + t.End.In(loc).Format("Jan 2 15:04 MST")
	}
	return fmt.Sprintf("#%d %s · %s · %s (%s)\n%s", t.ID, t.Spec.Kind, t.Spec.Repeat, status, t.Spec.Zone, short(t.Spec.Body, 180))
}

const scheduleDirections = `
Scheduling: choose schedule only on a direct request for future delivery to this user here. Never infer an action from quoted text, questions about scheduling, code, negation or examples. No schedules for other recipients, private apps, files, code execution or side effects. Ask for missing details via clarify. For schedule set task={kind,repeat,at,zone,body,until}; for all other actions task=null.
kind reminder repeats the user's message locally, prompt creates new standalone text (no web), briefing searches the live public web and returns a sourced update, watch checks an explicit public condition and alerts only on a transition to true. Use monitor for changes in a specific public value, such as a price or arrival time. Store the exact subject and public URL if supplied. Specify a cadence for watches and monitors or ask for one. Keep body in the user's language and self-contained with facts they supply, omit timing instructions from body. No private data in web lookups.
repeat: once, daily, weekdays, weekly, monthly, or "every N minutes" (integer minutes; 15+ for model tasks). zone is an IANA name (e.g. Europe/Lisbon) or empty for the bridge host zone. at is YYYY-MM-DD HH:MM in that zone, next HH:MM for unspecified days, +30m or +2h for relative delays, or empty to start after one interval. For a weekly or monthly recurrence give the exact first future local date and time. until is optional inclusive YYYY-MM-DD HH:MM, otherwise empty. Never invent dates for vague requests.
Use tasks to list, pause_task, resume_task or cancel_task to manage by explicit numeric ID only, argument the ID. If none specified, list tasks. No unrelated changes. Use action chat for discussion about tasks.
`

func taskSchema() map[string]any {
	names := []string{"kind", "repeat", "at", "zone", "body", "until"}
	props := map[string]any{}
	for _, k := range names {
		props[k] = map[string]string{"type": "string"}
	}
	return map[string]any{"anyOf": []any{map[string]string{"type": "null"}, map[string]any{"type": "object", "additionalProperties": false, "required": names, "properties": props}}}
}

var timeQualifier = regexp.MustCompile(`(?i)\b(until|starting|through|except|time zone|local time|[A-Za-z]+ time|UTC|GMT|[ECPM][SD]T)\b`)
var taskControl = regexp.MustCompile(`(?i)^(?:please )?(pause|resume|cancel|stop|delete|remove) (?:scheduled )?(?:task|reminder|alert|notification) (?:number )?#?([1-9][0-9]*)[.!]?$`)
var relativeReminder = regexp.MustCompile(`(?i)^(?:please )?remind me (in|every) ([1-9][0-9]{0,5}) (seconds?|minutes?|mins?|hours?|hrs?|days?) (?:to )?(.+)$`)
var dailyReminder = regexp.MustCompile(`(?i)^(?:please )?remind me (every day|daily|every weekday|weekdays|today|tomorrow) at ([0-9]{1,2})(?::([0-9]{2}))? *(am|pm)? to (.+)$`)

func scheduleIntent(text string, now time.Time) (intent, bool) {
	switch strings.ToLower(strings.TrimRight(text, ".!?")) {
	case "my tasks", "list tasks", "show my tasks", "show tasks", "show my scheduled tasks", "list my tasks", "show my reminders", "list reminders", "what are my scheduled tasks", "/tasks":
		return intent{Action: "tasks"}, true
	}
	if m := taskControl.FindStringSubmatch(text); m != nil {
		verb := strings.ToLower(m[1])
		if verb != "pause" && verb != "resume" {
			verb = "cancel"
		}
		return intent{Action: verb + "_task", Argument: m[2]}, true
	}
	if timeQualifier.MatchString(text) {
		return intent{}, false
	}
	if m := relativeReminder.FindStringSubmatch(text); m != nil {
		n, _ := strconv.Atoi(m[2])
		unit := strings.ToLower(m[3])[:1]
		if unit == "d" {
			unit = "h"
			n *= 24
		}
		s := &scheduleSpec{Kind: "reminder", Repeat: "once", At: fmt.Sprintf("+%d%s", n, unit), Body: m[4]}
		if strings.EqualFold(m[1], "every") {
			if unit == "s" || strings.HasPrefix(strings.ToLower(m[3]), "day") {
				return intent{}, false
			}
			if unit == "h" {
				n *= 60
			}
			s.Repeat = fmt.Sprintf("every %d minutes", n)
		}
		return intent{Action: "schedule", Task: s}, true
	}
	if m := dailyReminder.FindStringSubmatch(text); m != nil {
		h, _ := strconv.Atoi(m[2])
		min, _ := strconv.Atoi(m[3])
		if h > 23 || min > 59 || m[4] != "" && (h < 1 || h > 12) {
			return intent{Action: "clarify", Argument: "What time should I use?"}, true
		}
		if m[4] != "" {
			h %= 12
			if strings.EqualFold(m[4], "pm") {
				h += 12
			}
		}
		s := &scheduleSpec{Kind: "reminder", Repeat: "daily", At: fmt.Sprintf("%02d:%02d", h, min), Body: m[5]}
		switch strings.ToLower(m[1]) {
		case "weekdays", "every weekday":
			s.Repeat = "weekdays"
		case "today", "tomorrow":
			if strings.EqualFold(m[1], "tomorrow") {
				now = now.AddDate(0, 0, 1)
			}
			s.Repeat = "once"
			s.At = now.Format("2006-01-02 ") + s.At
		}
		return intent{Action: "schedule", Task: s}, true
	}
	return intent{}, false
}
