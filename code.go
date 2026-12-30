package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Retain only the first few KB. Avoid accumulating arbitrary console output.
type limitedLog struct{ strings.Builder }

func (l *limitedLog) Write(p []byte) (int, error) {
	if left := 8192 - l.Len(); left > 0 {
		l.Builder.Write(p[:min(left, len(p))])
	}
	return len(p), nil
}
func unfence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") && strings.HasSuffix(s, "```") {
		if _, body, ok := strings.Cut(s, "\n"); ok {
			return strings.TrimSpace(strings.TrimSuffix(body, "```"))
		}
	}
	return s
}

var usesFile = regexp.MustCompile(`\b(?:file\s*\.\s*(?:id|name|bytes|rows|sheets|text)\b|files\s*[.\[])`)

type jsFile struct {
	ID     int             `json:"id"`
	Name   string          `json:"name"`
	Text   string          `json:"text"`
	Raw    []byte          `json:"raw"`
	Sheets json.RawMessage `json:"sheets,omitempty"`
}

func (d *desk) codeFiles(ctx context.Context, selected []savedFile) ([]jsFile, string) {
	var files []jsFile
	var total int64
	for _, item := range selected {
		total += item.size
		if total > maxFile {
			return nil, "Select up to 16 MiB of files per calculation."
		}
		f, err := d.openFile(item)
		if err != nil {
			return nil, "Couldn’t open the selected file."
		}
		data := jsFile{ID: item.id, Name: f.name, Raw: f.data}
		kind := fileKind(f.name)
		switch kind {
		case "xlsx", "csv", "tsv":
			rows, err := fileOperation(ctx, "rows", kind, f.data)
			if err == nil {
				data.Sheets = rows
			}
			if kind == "xlsx" {
				data.Text, _ = extractFile(ctx, f)
			}
		case "docx", "pdf", "pptx":
			data.Text, _ = extractFile(ctx, f)
		}
		files = append(files, data)
	}
	return files, ""
}

//go:embed runner.js
var jsRunner string

func runJS(ctx context.Context, src string) string { return runWithFiles(ctx, src, nil) }
func runWithFiles(ctx context.Context, src string, files []jsFile) string {
	return (&jsWorkspace{}).run(ctx, src, files).text
}
func (d *desk) runCode(ctx context.Context, src string, files []jsFile) result {
	all, err := d.catalog()
	if err != nil {
		return say("I couldn’t list this chat’s files.")
	}
	w := jsWorkspace{desk: d, snapshot: all}
	return w.run(ctx, src, files)
}
func (w *jsWorkspace) run(ctx context.Context, src string, files []jsFile) result {
	src = unfence(src)
	if src == "" {
		return say("Try /run console.log(6 * 7)")
	}
	dir, err := os.MkdirTemp("", "bridge-js-")
	if err != nil {
		return say("Code runner unavailable.")
	}
	defer os.RemoveAll(dir)
	// A fixed entry point makes user imports dynamic, subject to Deno permissions.
	encoded, err := json.Marshal(map[string]any{"inputs": files, "source": src, "catalog": w.entries()})
	if err != nil || len(encoded) > 32<<20 {
		return say("Select fewer files for this calculation.")
	}
	entry := filepath.Join(dir, "runner.js")
	if os.WriteFile(entry, []byte(jsRunner), 0600) != nil {
		return say("Code runner unavailable.")
	}
	deno, err := tool("deno")
	if err != nil {
		return say("Code runner unavailable. Check Deno on the bridge host.")
	}
	cache := os.Getenv("CRAB_MODULE_CACHE")
	args := []string{"run", "--no-prompt", "--deny-read", "--deny-write", "--deny-net",
		"--deny-env", "--deny-run", "--deny-sys", "--deny-ffi", "--no-config", "--no-code-cache",
		"--no-lock", "--v8-flags=--max-old-space-size=160"}
	if cache == "" {
		cache = dir
		args = append(args, "--deny-import", "--no-remote", "--no-npm")
	} else {
		if !filepath.IsAbs(cache) || os.MkdirAll(cache, 0700) != nil {
			return say("The JavaScript module cache is unavailable.")
		}
		// npm resolution is separate from HTTPS imports. No lifecycle scripts.
		args = append(args, "--quiet", "--allow-import=esm.sh:443,jsr.io:443", "--node-modules-dir=none")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, deno, append(args, entry)...)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "DENO_DIR=" + cache, "DENO_NO_UPDATE_CHECK=1",
		"NO_COLOR=1", "TMPDIR=" + dir, "NPM_CONFIG_REGISTRY=https://registry.npmjs.org/"}
	var output limitedLog
	cmd.Stderr = &output
	err = w.exchange(ctx, cmd, encoded)
	if ctx.Err() != nil {
		return say("Code stopped after five seconds.")
	}
	text := strings.TrimSpace(strings.ToValidUTF8(output.String(), "?"))
	if err != nil {
		return say("JavaScript stopped. " + short(text, 1800))
	}
	if text == "" && len(w.pending) == 0 {
		return say("Finished with no output. Use console.log(...) or return a value.")
	}
	return w.publish(short(text, 3400))
}
