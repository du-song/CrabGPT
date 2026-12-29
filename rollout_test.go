package main

import (
	"bytes"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStagedUpdate(t *testing.T) {
	root := t.TempDir()
	release := filepath.Join(root, ".state", "release")
	if err := os.MkdirAll(release, 0700); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "bridge")
	staged := filepath.Join(release, "bridge")
	manifest := filepath.Join(release, "sha256")
	write := func(path string, b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(dest, []byte("previous"))
	write(staged, []byte("not executable"))
	write(manifest, []byte("wrong"))
	if _, e := installRelease(root); e == nil {
		t.Fatal("bad checksum")
	}
	checksum, _ := digest(staged)
	write(manifest, []byte(checksum))
	if _, e := installRelease(root); e == nil {
		t.Fatal("not a bridge executable")
	}
	if data, _ := os.ReadFile(dest); string(data) != "previous" {
		t.Fatal("old version lost")
	}
	if err := os.Rename(staged, staged+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(staged+".real", staged); err != nil {
		t.Fatal(err)
	}
	if trustedPath(staged, false) {
		t.Fatal("symlink trusted")
	}
	if err := os.Remove(staged); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("UPDATE_TEST_BINARY")
	if path == "" {
		return
	}
	exe, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write(staged, exe)
	sum, err := digest(staged)
	if err != nil {
		t.Fatal(err)
	}
	write(manifest, []byte(sum))
	if _, e := installRelease(root); e != nil {
		t.Fatal(e)
	}
	if data, _ := os.ReadFile(dest); !bytes.Equal(data, exe) {
		t.Fatal("incorrect installed build")
	}
	if prev, _ := os.ReadFile(dest + ".previous"); string(prev) != "previous" {
		t.Fatal("no backup")
	}
	if _, e := installRelease(root); e == nil {
		t.Fatal("installed twice")
	}
}
func TestUpdateStrictControl(t *testing.T) {
	j := localChat()
	j.prompt = "apply bridge update"
	if !j.literal("apply bridge update") {
		t.Fatal("missing explicit command")
	}
	for _, other := range []job{
		{to: j.to, quote: "old", prompt: j.prompt},
		{to: j.to, document: &waE2E.DocumentMessage{}, prompt: j.prompt},
		{to: j.to, voice: &waE2E.AudioMessage{}, prompt: j.prompt},
		{to: j.to, prompt: "apply bridge update https://example.org"},
		{to: j.account, prompt: j.prompt},
	} {
		if other.literal(j.prompt) {
			t.Fatal("untrusted activation")
		}
	}
}
func TestHealthReportLocal(t *testing.T) {
	dir := t.TempDir()
	m := testMail(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\necho PRIVATE_SENTINEL\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CRAB_CODEX", filepath.Join(dir, "codex"))
	b := bridge{mail: m, state: state{Status: "connected"}}
	j := localChat()
	j.id = "health"
	m.submit(j, "", "check bridge health")
	r := b.health(t.Context(), j)
	if !strings.Contains(r, "0 active or queued") {
		t.Fatal(r)
	}
	if !strings.Contains(r, "signed in") || !strings.Contains(r, "0 waiting") || strings.Contains(r, "PRIVATE_SENTINEL") {
		t.Fatal(r)
	}
}
func TestJSUtilities(t *testing.T) {
	j := localChat()
	d := loadDesk(t.TempDir(), j)
	saveFixture(t, d, "fares.csv", []byte("vehicle,price\nBus,17\nTrain,25"))
	j.prompt = "Search my files for Train"
	b := bridge{}
	r, e := b.process(t.Context(), j, d, &sessions{})
	if e != nil || !strings.Contains(r.text, "#1 fares.csv") || !strings.Contains(r.text, "Train,25") {
		t.Fatal(r.text, e)
	}
	for _, style := range []string{"line", "bar"} {
		out := d.runCode(t.Context(), `workspace.chart("fares.png",workspace.read(1).rows.slice(1),"Average fare","`+style+`")`, nil)
		cfg, kind, err := inspectPhoto(out.file.data)
		if err != nil || kind != "png" || cfg.Width != 1200 {
			t.Fatal(out.text, err)
		}
	}
}
