package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.mau.fi/whatsmeow/types"
)

func TestJavaScriptWorkspaceAcrossMessages(t *testing.T) {
	j := localChat()
	dir := t.TempDir()
	d := loadDesk(dir, j)
	saveFixture(t, d, "fares.csv", []byte("name,amount\nTrain,17\nBus,25"))
	d.retain(fileResult(attachment{"prior.txt", []byte("USD")}))
	other := j
	other.to = types.NewJID("888", types.GroupServer)
	saveFixture(t, loadDesk(dir, other), "other-chat.txt", []byte("private"))
	b := &bridge{}
	s := &sessions{}
	process := func(prompt string) result {
		t.Helper()
		j.prompt = prompt
		out, err := b.process(t.Context(), j, d, s)
		if err != nil {
			t.Fatal(err)
		}
		return d.retain(out)
	}
	r := process(`/run const all=workspace.list()
 const fares=workspace.read(all.find(x=>x.path=="uploads/fares.csv"))
 const currency=workspace.read("outputs/prior.txt").text
 const total=fares.rows.slice(1).reduce((s,row)=>s+Number(row[1]),0)
 workspace.write("outputs/summary.txt",currency+" "+total)
 return all.length`)
	if !strings.Contains(r.text, "Saved #3 summary.txt") || !strings.HasSuffix(r.text, "\n2") || string(r.file.data) != "USD 42" {
		t.Fatalf("%q (%s)", r.text, r.file.data)
	}
	if r = process(`Run this code: return file.text`); r.text != "USD 42" {
		t.Fatal(r.text)
	}
	d = loadDesk(dir, j)
	if r = process("Send me file #3"); string(r.file.data) != "USD 42" {
		t.Fatal(r.text)
	}
	r = process(`/run const prev=workspace.read(3);workspace.write("summary.txt",prev.text+" revised")`)
	if !strings.Contains(r.text, "Saved #4") {
		t.Fatal(r.text)
	}
	d = loadDesk(dir, j)
	r = process(`/run return [workspace.read("#3").text,workspace.read("summary.txt").text].join("|")`)
	if r.text != "USD 42|USD 42 revised" {
		t.Fatal(r.text)
	}
	r = process(`/run workspace.write("chunk.bin",new Uint8Array(250000).fill(98))`)
	if !bytes.Equal(r.file.data, bytes.Repeat([]byte("b"), 250000)) {
		t.Fatal("binary transfer", r.text)
	}
	r = process(`/run return workspace.read("chunk.bin").bytes().length`)
	if r.text != "250000" {
		t.Fatal(r.text)
	}
	all, err := d.catalog()
	if err != nil || len(all) != 5 || filepath.Dir(all[0].disk) != "outputs" || filepath.Dir(all[4].disk) != "uploads" {
		t.Fatal(err, all)
	}
}
func TestJSWorkspaceRejectsUnsafeWrites(t *testing.T) {
	d := loadDesk(t.TempDir(), localChat())
	original := saveFixture(t, d, "original.txt", []byte("keep"))
	if err := os.Symlink(d.path, filepath.Join(d.workspace(), "uploads", "000000002-in-private.txt")); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{
		`workspace.write("../a","bad")`,
		`workspace.write("uploads/original.txt","bad")`,
		`workspace.write("outputs/../../a","bad")`,
		`workspace.write("outputs/../uploads/a","bad")`,
		`workspace.read("../private.txt")`,
		`workspace.read("other-chat.txt")`,
		`workspace.read("private.txt")`,
		`workspace.write("incomplete.txt","bad");throw Error("failed")`,
		`workspace.write("a","data");workspace.write("a","data")`,
		`for(let i=0;i<9;i++)workspace.write("test"+i,"data")`,
		`workspace.write("a","data");Deno.stdout.writeSync(new Uint8Array([255,255,255,255]))`,
	} {
		r := d.runCode(t.Context(), src, nil)
		if !strings.HasPrefix(r.text, "JavaScript stopped") || len(r.file.data) != 0 {
			t.Fatal(src, r.text)
		}
	}
	if all, err := d.catalog(); err != nil || len(all) != 1 {
		t.Fatal("failed run created output", all, err)
	}
	if a, err := d.openFile(original); err != nil || string(a.data) != "keep" {
		t.Fatal("original changed")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(d.workspace(), "outputs")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.storeFile(attachment{"a.txt", []byte("test")}, "out"); err == nil {
		t.Fatal("followed link")
	}
}
func TestLegacyFileLayout(t *testing.T) {
	d := loadDesk(t.TempDir(), localChat())
	if err := os.MkdirAll(d.workspace(), 0700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(d.workspace(), "000000006-out-old.txt")
	if err := os.WriteFile(old, []byte("saved"), 0600); err != nil {
		t.Fatal(err)
	}
	next := saveFixture(t, d, "test.txt", []byte("new"))
	if next.id != 7 {
		t.Fatal("numbering changed")
	}
	r := d.runCode(t.Context(), `return workspace.read("outputs/old.txt").text`, nil)
	if r.text != "saved" {
		t.Fatal(r.text)
	}
}

func TestWorkspaceTable(t *testing.T) {
	d := loadDesk(t.TempDir(), localChat())
	r := d.runCode(t.Context(), `workspace.write("totals.xlsx",[["Fare"],[42]])`, nil)
	if !bytes.HasPrefix(r.file.data, []byte("PK")) {
		t.Fatal("workbook", r.text)
	}
	r = d.runCode(t.Context(), `return workspace.read("outputs/totals.xlsx").rows[1][0]`, nil)
	if r.text != "42" {
		t.Fatal(r.text)
	}
}
