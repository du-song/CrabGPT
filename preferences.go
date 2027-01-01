package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type preferences struct {
	NoTranscript bool `json:",omitempty"`
	Model        string
	Notes        []string
	Persist      bool
	History      []turn
}
type desk struct {
	cache                      *chatCache
	archive                    *archive
	beforeRecent               int64
	busy                       bool
	attachmentSeq, downloadSeq int64
	order                      []int64
	// Only the inbox owner commits changes from concurrent requests.
	pending                  *changes
	epoch, latest, selection int64
	prefs                    preferences
	path                     string
	models                   []string
	history                  []turn
	last                     time.Time
	document                 string
	activeID                 int
	lastAnswer               string
	download                 attachment
}

func deskPath(folder string, j job) string {
	scope := j.account.String() + "|" + j.to.String()
	if j.generation > 0 {
		scope += fmt.Sprintf("|generation-%d", j.generation)
	}
	if j.room > 0 {
		scope += fmt.Sprintf("|group-%d", j.room)
	}
	key := sha256.Sum256([]byte(scope))
	return filepath.Join(folder, fmt.Sprintf("chat-%x.json", key[:12]))
}

func loadDesk(folder string, j job) *desk {
	d := &desk{path: deskPath(folder, j), last: time.Now()}
	if data, err := os.ReadFile(d.path); err == nil {
		var p preferences
		if json.Unmarshal(data, &p) == nil {
			d.prefs = p
			if p.Persist {
				d.history = p.History
			}
		}
	}
	return d
}
func (d *desk) save() error {
	if d.prefs.Persist {
		d.prefs.History = d.history
	} else {
		d.prefs.History = nil
	}
	data, err := json.Marshal(d.prefs)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(d.path), ".chat-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), d.path)
}
func (d *desk) expire() {
	if time.Since(d.last) > 30*time.Minute {
		if !d.prefs.Persist {
			d.history = nil
			d.order = nil
		}
		d.document = ""
		d.activeID = 0
		d.lastAnswer = ""
		d.download = attachment{}
	}
}
func (d *desk) remember(question, answer string) error {
	if d.pending != nil {
		d.pending.turn = &turn{question, answer}
		return nil
	}
	return d.rememberOrdered(0, question, answer)
}
func (d *desk) rememberOrdered(seq int64, question, answer string) error {
	// Loaded or quoted context predates all pending messages.
	if len(d.order) != len(d.history) {
		d.order = make([]int64, len(d.history))
	}
	pos := len(d.order)
	for pos > 0 && d.order[pos-1] > seq {
		pos--
	}
	d.order = slices.Insert(d.order, pos, seq)
	d.history = slices.Insert(d.history, pos, turn{short(question, 2500), short(answer, 3800)})
	n := 5
	if d.prefs.Persist {
		n = 20
	}
	if len(d.history) > n {
		d.history = d.history[len(d.history)-n:]
		d.order = d.order[len(d.order)-n:]
	}
	d.last = time.Now()
	if d.prefs.Persist {
		return d.save()
	}
	return nil
}
func (d *desk) clear() {
	d.cache.drop(d.path)
	d.epoch++
	d.document = ""
	d.activeID = 0
	d.lastAnswer = ""
	d.download = attachment{}
	d.history = nil
	d.order = nil
}
func (d *desk) memory(cmd, arg string) string {
	old := *d
	result := ""
	switch cmd {
	case "/reset":
		d.clear()
		result = "Chat context cleared. Saved files and notes remain on the bridge host."
		if d.recording() {
			result = "Chat transcript and summary cleared. Saved files and notes remain."
		}
	case "/remember":
		if arg == "" || len(arg) > 1000 {
			return "Use /remember followed by a short preference (up to 1,000 bytes)."
		}
		if len(d.prefs.Notes) >= 30 {
			return "Memory is full. Use /memory and /forget 2 to remove a note."
		}
		if slices.Contains(d.prefs.Notes, arg) {
			return "That note is already saved."
		}
		d.prefs.Notes = append(d.prefs.Notes, arg)
		result = "Saved on the bridge host for ordinary chat."
	case "/memory":
		switch strings.ToLower(arg) {
		case "on":
			d.prefs.Persist = true
			result = "History on. Up to 20 recent exchanges are saved locally, including current context."
			if d.archive != nil {
				d.prefs.NoTranscript = false
				d.prefs.Persist = false
				result = "History on. New exchanges will be saved locally until cleared."
			}
		case "off":
			d.prefs.Persist = false
			d.prefs.NoTranscript = true
			d.clear()
			result = "Saved history cleared and switched off. Explicit notes remain."
		case "":
			info := "History off. Recent context expires after 30 minutes."
			if d.prefs.Persist {
				info = "History on. Up to 20 exchanges are saved locally."
			}
			if d.recording() {
				info = "History on. This chat’s transcript is saved locally until cleared."
			}
			for i, n := range d.prefs.Notes {
				info += fmt.Sprintf("\n%d. %s", i+1, short(n, 92))
			}
			return info + "\n/remember … · /forget 2 · /forget all · /memory on or off"
		default:
			return "Use /memory, /memory on, or /memory off."
		}
	case "/forget":
		if strings.EqualFold(arg, "all") {
			d.prefs.Notes = nil
			d.prefs.Persist = false
			d.prefs.NoTranscript = true
			d.clear()
			result = "Notes and history cleared. History off. Saved files remain on the bridge host."
		} else {
			n, err := strconv.Atoi(arg)
			if err != nil || n < 1 || n > len(d.prefs.Notes) {
				return "Use /memory to see note numbers, then /forget 2."
			}
			d.prefs.Notes = slices.Delete(slices.Clone(d.prefs.Notes), n-1, n)
			result = "Note removed. Use /reset to clear earlier conversation too."
		}
	}
	if d.archive != nil && d.epoch != old.epoch {
		if err := d.archive.erase(); err != nil {
			*d = old
			return "Could not clear local history."
		}
	}
	if err := d.save(); err != nil {
		*d = old
		return "Could not save changes to local memory."
	}
	return result
}

var modelName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)

func availableModels(ctx context.Context, api appAPI) []string {
	var r struct {
		Data []struct {
			Model  string
			Hidden bool
		}
	}
	var choices []string
	if api != nil && api.call(ctx, "model/list", params{"includeHidden": false, "limit": 100}, &r) == nil {
		for _, m := range r.Data {
			if !m.Hidden && modelName.MatchString(m.Model) {
				choices = append(choices, m.Model)
			}
		}
	}
	if len(choices) == 0 {
		var local struct {
			Models []struct{ Slug, Visibility string }
		}
		raw, _ := os.ReadFile(filepath.Join(codexHome(), "models_cache.json"))
		if json.Unmarshal(raw, &local) == nil {
			for _, m := range local.Models {
				if m.Visibility == "list" && modelName.MatchString(m.Slug) {
					choices = append(choices, m.Slug)
				}
			}
		}
	}
	return choices
}
func (d *desk) model(ctx context.Context, api appAPI, arg string) string {
	if arg != "default" && (len(d.models) == 0 || arg == "") {
		d.models = availableModels(ctx, api)
	}
	if d.pending != nil {
		choices := d.models
		d.pending.model = true
		return d.change(func(live *desk) result {
			live.models = choices
			return say(live.selectModel(arg))
		}).text
	}
	return d.selectModel(arg)
}
func (d *desk) selectModel(arg string) string {
	if arg == "" {
		lines := []string{"Bridge model · " + defaultName(d.prefs.Model)}
		if len(d.models) == 0 {
			return lines[0] + "\nNo model list available yet. Try /models later or /model default."
		}
		for i, m := range d.models {
			lines = append(lines, fmt.Sprintf("%d. %s", i+1, m))
		}
		return strings.Join(lines, "\n") + "\n/model 2 or /model default. Coding sessions keep their own model."
	}
	if n, err := strconv.Atoi(arg); err == nil && n >= 1 && n <= len(d.models) {
		arg = d.models[n-1]
	}
	if arg == "default" {
		arg = ""
	} else if !slices.Contains(d.models, arg) {
		return "Unknown model. Send /models to see choices."
	}
	prev := d.prefs.Model
	d.prefs.Model = arg
	if d.save() != nil {
		d.prefs.Model = prev
		return "Couldn’t save the selection."
	}
	return "Bridge model · " + defaultName(arg)
}
func defaultName(model string) string {
	if model == "" {
		return "default"
	}
	return model
}
