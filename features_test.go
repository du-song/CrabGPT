package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestFileRoundTrip(t *testing.T) {
	for _, kind := range []string{"docx", "pdf", "xlsx", "csv", "txt", "md"} {
		t.Run(kind, func(t *testing.T) {
			src := "# Plan\n## Fare\n- Flight 42"
			if kind == "xlsx" || kind == "csv" {
				src = `[["Fare","Price"],["Flight",42],["=2+3",0]]`
			}
			out, err := fileOperation(t.Context(), "write", kind, []byte(src))
			if err != nil {
				t.Fatal(err)
			}
			if kind == "xlsx" {
				z, err := zip.NewReader(bytes.NewReader(out), int64(len(out)))
				if err != nil {
					t.Fatal(err)
				}
				f, err := z.Open("xl/worksheets/sheet1.xml")
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				raw, err := io.ReadAll(f)
				if err != nil || bytes.Contains(raw, []byte("<f>")) {
					t.Fatal("unexpected formula")
				}
			}
			text, err := fileOperation(t.Context(), "read", kind, out)
			if err != nil || !strings.Contains(string(text), "Flight") || !strings.Contains(string(text), "42") {
				t.Fatalf("bad read %s %v", text, err)
			}
			if kind == "csv" && !strings.Contains(string(text), "'=2+3") {
				t.Fatal("unsafe CSV")
			}
		})
	}
	if _, err := fileOperation(t.Context(), "read", "xlsx", []byte("invalid")); err == nil {
		t.Fatal("accepted invalid archive")
	}
	if _, err := fileOperation(t.Context(), "read", "txt", make([]byte, (16<<20)+1)); err == nil {
		t.Fatal("accepted oversized file")
	}
	text, err := fileOperation(t.Context(), "read", "txt", bytes.Repeat([]byte("a"), 80001))
	if err != nil || !bytes.Contains(text, []byte("Truncated")) {
		t.Fatal("missing truncation warning")
	}
}

func TestScannedPDF(t *testing.T) {
	path := os.Getenv("CRAB_TESSDATA")
	if path == "" {
		t.Skip("local PDF OCR disabled")
	}
	python, err := tool("python3")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := exec.CommandContext(t.Context(), python, "-I", "-B", "-c", `
import io, sys
from PIL import Image, ImageDraw, ImageFont
img = Image.new("RGB", (1500,400), "white")
ImageDraw.Draw(img).text((75,150), "CrabGPT Invoice 48275", fill="black", font=ImageFont.load_default(size=75))
buf = io.BytesIO()
img.save(buf, "PDF", resolution=150)
sys.stdout.buffer.write(buf.getvalue())
`).Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_TESSDATA", "")
	if text, _ := fileOperation(t.Context(), "read", "pdf", raw); len(text) != 0 {
		t.Fatal("unexpected PDF text layer")
	}
	t.Setenv("CRAB_TESSDATA", path)
	text, err := fileOperation(t.Context(), "read", "pdf", raw)
	if err != nil || !bytes.Contains(text, []byte("OCR")) || !bytes.Contains(text, []byte("48275")) {
		t.Fatalf("OCR %q %v", text, err)
	}
}

func TestJSRunner(t *testing.T) {
	t.Setenv("CRAB_MODULE_CACHE", "")
	if out := runJS(t.Context(), "return 6*7"); out != "42" {
		t.Fatal(out)
	}
	if out := runJS(t.Context(), `for (const name of ["read","write","net","env","run","ffi","sys","import"]) console.log(Deno.permissions.querySync({name}).state)`); strings.Count(out, "denied") != 8 {
		t.Fatal(out)
	}
	if out := runJS(t.Context(), `console.log("a".repeat(50000))`); len(out) > 3500 || len(out) < 3000 {
		t.Fatal("output limit", len(out))
	}
}

func TestModulePermissions(t *testing.T) {
	t.Setenv("CRAB_MODULE_CACHE", t.TempDir())
	if out := runJS(t.Context(), `for (const name of ["read","write","net","env","run","ffi","sys"]) console.log(Deno.permissions.querySync({name}).state)`); strings.Count(out, "denied") != 7 {
		t.Fatal(out)
	}
	for _, src := range []string{
		`await import("https://deno.land/std/path/mod.ts")`,
		`await import("https://esm.sh.example.org/test")`,
		`await import("http://esm.sh/test")`,
		`await import("https://jsr.io:8443/test")`,
		`await fetch("https://esm.sh/")`,
		`await Deno.readTextFile("/etc/hostname")`,
		`new Deno.Command("/usr/bin/true").outputSync()`,
	} {
		if out := runJS(t.Context(), src); !strings.HasPrefix(out, "JavaScript stopped.") || !strings.Contains(strings.ToLower(out), "requires") {
			t.Fatalf("%s: %q", src, out)
		}
	}
}

func TestModuleSourcesLive(t *testing.T) {
	if os.Getenv("MODULE_TEST") != "1" {
		t.Skip()
	}
	for _, src := range []string{
		`const {Decimal}=await import("npm:decimal.js@10.6.0"); return new Decimal("0.1").plus("0.2").toString()`,
		`const {default:Decimal}=await import("https://esm.sh/decimal.js@10.6.0"); return new Decimal("0.1").plus("0.2").toString()`,
		`const {parse}=await import("jsr:@std/semver@1.0.8"); return parse("0.3.0").minor/10`,
	} {
		if out := runJS(t.Context(), src); out != "0.3" {
			t.Fatalf("%s: %q", src, out)
		}
	}
}

func TestAttachmentCommands(t *testing.T) {
	phone := types.NewJID("123", types.DefaultUserServer)
	group := types.NewJID("999", types.GroupServer)
	now := time.Now()
	caption := "/run return 42"
	doc := &waE2E.DocumentMessage{Caption: &caption}
	m := &events.Message{Info: types.MessageInfo{ID: "d", Timestamp: now, MessageSource: types.MessageSource{IsFromMe: true, IsGroup: true, Sender: phone, Chat: group}}, Message: &waE2E.Message{DocumentMessage: doc}}
	check := func(want bool, action string) {
		t.Helper()
		j, ok := route(m, phone, types.EmptyJID, group, now)
		cmd, _ := bridgeCommand(j)
		if ok != want || ok && (j.document != doc || cmd != action || j.prompt == "") {
			t.Fatalf("unexpected attachment route %v %s", ok, cmd)
		}
	}
	check(true, "/read")
	caption = "/memory on"
	check(true, "/read")
	caption = "/sheet organize"
	check(true, "/sheet")
	caption = ""
	check(true, "/read")
	caption = replyPrefix + "Report.docx"
	check(false, "")
	yes := true
	caption = "/read total"
	doc.ContextInfo = &waE2E.ContextInfo{IsForwarded: &yes}
	check(false, "")
	doc.ContextInfo = nil
	m.Info.IsFromMe = false
	check(false, "")
	m.Info.IsFromMe = true
	m.IsViewOnce = true
	check(false, "")
	m.IsViewOnce = false
	quote := &waE2E.ContextInfo{QuotedMessage: m.Message}
	m.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{ContextInfo: quote, Text: &caption}}
	check(true, "/read")
	remote := "111@g.us"
	quote.RemoteJID = &remote
	check(false, "")
	for _, j := range []job{{to: group, voice: &waE2E.AudioMessage{}}, {to: group, photo: &waE2E.ImageMessage{}}, {to: phone}} {
		j.prompt = "/run return 42"
		if cmd, _ := bridgeCommand(j); cmd != "" {
			t.Fatal(cmd)
		}
	}
}

type modelFixture struct{}

func (modelFixture) call(_ context.Context, method string, p params, out any) error {
	if method != "model/list" || p["includeHidden"] != false {
		panic("unexpected method")
	}
	return json.Unmarshal([]byte(`{"data":[{"model":"alpha"},{"model":"hidden","hidden":true},{"model":"--unsafe"},{"model":"beta"}]}`), out)
}

func TestLocalSettings(t *testing.T) {
	dir := t.TempDir()
	j := job{to: types.NewJID("123", types.GroupServer)}
	d := loadDesk(dir, j)
	d.memory("/remember", "metric")
	d.remember("one", "two")
	if len(loadDesk(dir, j).history) != 0 {
		t.Fatal("saved without permission")
	}
	d.memory("/memory", "on")
	for range 23 {
		if err := d.remember("three", "four"); err != nil {
			t.Fatal(err)
		}
	}
	if choices := d.model(t.Context(), modelFixture{}, ""); !strings.Contains(choices, "2. beta") || strings.Contains(choices, "unsafe") || strings.Contains(choices, "hidden") {
		t.Fatal(choices)
	}
	d.model(t.Context(), nil, "2")
	d.model(t.Context(), nil, "--unknown")
	d = loadDesk(dir, j)
	if len(d.history) != 20 || d.prefs.Model != "beta" || len(d.prefs.Notes) != 1 {
		t.Fatal("settings not restored")
	}
	if info, err := os.Stat(d.path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("incorrect permissions")
	}
	if len(loadDesk(dir, job{}).prefs.Notes) != 0 {
		t.Fatal("shared notes")
	}
	d.document = "sensitive"
	d.download = attachment{"test", []byte("data")}
	d.last = time.Now().Add(-time.Hour)
	d.expire()
	if len(d.history) != 20 || d.document != "" || len(d.download.data) != 0 {
		t.Fatal("expiry")
	}
	d.memory("/reset", "")
	if d = loadDesk(dir, j); len(d.history) > 0 || len(d.prefs.Notes) != 1 {
		t.Fatal("reset")
	}
	d.memory("/forget", "all")
	if d = loadDesk(dir, j); len(d.prefs.Notes) > 0 || d.prefs.Persist || d.prefs.Model != "beta" {
		t.Fatal("forget")
	}
}

func TestFileAndEditOptions(t *testing.T) {
	dir := t.TempDir()
	fake := `#!/bin/sh
printf '%s\n' "$@" > "$HOME/flags"
/bin/cat > "$HOME/request"
printf '%s\n' '{"type":"item.completed","item":{"type":"web_search"}}' '{"type":"item.completed","item":{"type":"agent_message","phase":"final_answer","text":"Report https://example.com and https://example.org"}}' '{"type":"turn.completed"}'
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 50, 50))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		options requestOptions
		photo   []byte
		checks  []string
	}{
		{requestOptions{model: "beta", edit: true}, img.Bytes(), []string{"--model\nbeta", "--enable\nimage_generation", "--image\n", "--web-search\ndisabled", "edit target"}},
		{requestOptions{document: "secret", notes: []string{"metric"}}, nil, []string{"--disable\nimage_generation", "--web-search\ndisabled", `"Attachment":"secret"`, `"SavedNotes":["metric"]`}},
		{requestOptions{format: "xlsx"}, nil, []string{"JSON array", "--web-search\ndisabled"}},
		{requestOptions{research: "Compare sources"}, nil, []string{"Compare sources", "--web-search\nlive", "--disable\nimage_generation"}},
	} {
		r, err := query(t.Context(), nil, "question", tc.photo, tc.options)
		if err != nil || !hasSources(r.text) {
			t.Fatal(r, err)
		}
		flags, _ := os.ReadFile(filepath.Join(dir, "flags"))
		request, _ := os.ReadFile(filepath.Join(dir, "request"))
		for _, part := range tc.checks {
			if !strings.Contains(string(flags)+string(request), part) {
				t.Errorf("missing %s", part)
			}
		}
	}
	if hasSources("https://a.test/1 https://www.a.test/2 http://localhost/test") {
		t.Fatal("duplicate sources")
	}
}

func TestReportFlow(t *testing.T) {
	if webActivity([]byte(`{"type":"item.completed","item":{"type":"agent_message","text":"web_search"}}`)) || webActivity([]byte(`{"type":"item.completed","item":{"type":"web_search","status":"failed"}}`)) {
		t.Fatal("false evidence")
	}
	dir := t.TempDir()
	fake := `#!/bin/sh
data=$(/bin/cat)
case "$data" in
 *"First pass"*"attach a Word report"*) phase='[DOCX]\nCross-check';;
 *"First pass"*) phase="Cross-check";;
 *) phase="First pass";;
esac
echo '{"type":"item.completed","item":{"type":"tool_call","tool":"web_search"}}'
printf '%s\n' '{"type":"item.completed","item":{"type":"agent_message","text":"'"$phase"' https://example.com/a https://example.org/b"}}'
echo '{"type":"turn.completed"}'
`
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	res := researchReport(t.Context(), func(context.Context, job) bool { return true }, job{}, "", "Compare claims")
	if res.file.name != "Research.docx" || !strings.Contains(res.text, "Cross-check") {
		t.Fatal(res.text, res.file.name)
	}
	text, err := fileOperation(t.Context(), "read", "docx", res.file.data)
	if err != nil || !hasSources(string(text)) {
		t.Fatal("sources missing")
	}
	f := newRoomFixture(t)
	f.activateSolo(t)
	f.send(f.owner, "airplane mode for 4 hours")
	ctx := f.mail.withReplySkill(t.Context(), localChat())
	inline := researchReport(ctx, func(context.Context, job) bool { return true }, localChat(), "", "Compare claims")
	if len(inline.file.data) != 0 || !hasSources(inline.text) || !strings.Contains(inline.text, "Cross-check") {
		t.Fatal("missing inline research", inline.text)
	}
	explicit := researchReport(ctx, func(context.Context, job) bool { return true }, localChat(), "", "Please attach a Word report")
	if explicit.file.name != "Research.docx" || strings.Contains(explicit.text, "[DOCX]") {
		t.Fatal("explicit Word report", explicit.file.name, explicit.text)
	}
	res = researchReport(t.Context(), func(context.Context, job) bool { return false }, job{}, "", "test")
	if res.text != "" || len(res.file.data) > 0 {
		t.Fatal("membership change")
	}
}

func TestStandaloneToolsInSelectedSession(t *testing.T) {
	testStandaloneTools(t, localChat())
}

func TestSelfStandaloneTools(t *testing.T) {
	j := localChat()
	j.to = j.account
	testStandaloneTools(t, j)
}

func testStandaloneTools(t *testing.T, j job) {
	t.Helper()
	d := loadDesk(t.TempDir(), j)
	b := &bridge{mail: testMail(t, t.TempDir())}
	s := &sessions{current: thread{ID: "connected"}, recipient: j}
	for _, tc := range []struct{ cmd, contains string }{
		{"/memory on", "History on"}, {"/remember metric", "Saved"}, {"/memory", "metric"}, {"/run return 17+25", "42"}, {"/edit remove background", "Send a photo"}, {"/research status", "No active research"}, {"/help", "/download"}, {"/reset", "cleared"},
	} {
		j.prompt = tc.cmd
		res, err := b.process(t.Context(), j, d, s)
		if err != nil || !strings.Contains(res.text, tc.contains) || s.current.ID != "connected" {
			t.Fatalf("%s %s %v", tc.cmd, res.text, err)
		}
	}
	d.lastAnswer = "Exported result"
	j.prompt = "/doc"
	res, err := b.process(t.Context(), j, d, s)
	if err != nil || res.file.name != "ChatGPT.docx" {
		t.Fatal("export", err)
	}
	d.download = res.file
	j.prompt = "/download"
	again, err := b.process(t.Context(), j, d, s)
	if err != nil || !bytes.Equal(again.file.data, res.file.data) {
		t.Fatal("download", err)
	}
}
