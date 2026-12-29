package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"
)

// Resolve commands before entering a helper's temporary working directory.
// Explicit settings are authoritative. Never run a namesake from a relative PATH.
func tool(name string) (string, error) {
	var override string
	var candidates []string
	switch name {
	case "python3":
		override = "CRAB_PYTHON"
		home, _ := os.UserHomeDir()
		candidates = append(candidates, ".venv/bin/python3", filepath.Join(home, ".cache/codex-runtimes/codex-primary-runtime/dependencies/python/bin/python3"))
	case "whisper-cli":
		override = "CRAB_WHISPER"
		candidates = append(candidates, "voice/whisper-cli")
	case "ffmpeg":
		override = "CRAB_FFMPEG"
	case "deno":
		override = "CRAB_DENO"
	case "codex":
		override = "CRAB_CODEX"
	default:
		return "", exec.ErrNotFound
	}
	if p := os.Getenv(override); p != "" {
		if !filepath.IsAbs(p) {
			return "", fmt.Errorf("%s must be absolute", override)
		}
		return exec.LookPath(p)
	}
	for _, p := range candidates {
		if abs, err := filepath.Abs(p); err == nil {
			if file, e := exec.LookPath(abs); e == nil {
				return file, nil
			}
		}
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(p) {
		return "", exec.ErrDot
	}
	return p, nil
}

func voiceModel() string {
	if path := os.Getenv("CRAB_WHISPER_MODEL"); path != "" {
		return path
	}
	return filepath.Join("voice", "ggml-base.bin")
}
func codexHome() string {
	if p := os.Getenv("CODEX_HOME"); p != "" {
		return p
	}
	return filepath.Join(os.Getenv("HOME"), ".codex")
}
func controlSocket() string {
	return filepath.Join(codexHome(), "app-server-control", "app-server-control.sock")
}
func projectsRoot() string {
	if p := os.Getenv("CRAB_PROJECTS_DIR"); p != "" {
		return p
	}
	return filepath.Join(os.Getenv("HOME"), "Projects")
}

// A single budget for model processes across chat, standalone jobs, research
// and the scheduler. Queueing here never occupies the inbox owner.
type slots chan struct{}

func (s slots) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil || s == nil {
		return err
	}
	select {
	case s <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s slots) release() {
	if s != nil {
		<-s
	}
}

var modelSlots slots
var speechSlots = make(slots, 1)

func processLimit(key string, fallback int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 16 {
		return 0, fmt.Errorf("%s must be 1 through 16", key)
	}
	return n, nil
}

func modelLimit() (int, error) {
	return processLimit("CRAB_MODEL_LIMIT", 4)
}

// Keep CPU headroom for other requests during local transcription.
func voiceThreads(cpus int) (int, error) {
	return processLimit("CRAB_VOICE_THREADS", min(4, max(1, cpus/2)))
}

func checkSQLite() error {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	var ok int
	return db.QueryRow("SELECT 1").Scan(&ok)
}

// Offline preflight. Does not open the live databases, log in, or start the service.
func doctor(w io.Writer) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fmt.Fprintf(w, "CrabGPT · %s/%s · %s\n", runtime.GOOS, runtime.GOARCH, runtime.Version())
	ok := true
	check := func(label string, err error, required bool) {
		state := "ready"
		if err != nil {
			state = "unavailable (optional)"
			if required {
				state = "unavailable (required)"
				ok = false
			}
		}
		fmt.Fprintf(w, "%-32s %s\n", label, state)
	}
	check("SQLite (build with CGO)", checkSQLite(), true)
	limit, err := modelLimit()
	check(fmt.Sprintf("Concurrent model requests (%d)", limit), err, true)
	threads, err := voiceThreads(runtime.GOMAXPROCS(0))
	check(fmt.Sprintf("Whisper CPU threads (%d)", threads), err, true)
	for _, name := range []string{"codex", "python3", "deno", "ffmpeg", "whisper-cli"} {
		path, e := tool(name)
		if e == nil {
			switch name {
			case "python3":
				e = exec.CommandContext(ctx, path, "-I", "-B", "-c", "import pypdf,docx,pptx,openpyxl,xlsxwriter,reportlab; from PIL import ImageFont; ImageFont.load_default(size=14)").Run()
			case "deno":
				if runJS(ctx, "return 6*7") != "42" {
					e = errors.New("sandbox check failed")
				}
			case "ffmpeg":
				e = exec.CommandContext(ctx, path, "-version").Run()
			case "whisper-cli":
				e = exec.CommandContext(ctx, path, "--help").Run()
			default:
				e = exec.CommandContext(ctx, path, "--version").Run()
			}
		}
		check(name, e, name == "codex")
	}
	info, err := os.Stat(voiceModel())
	if err == nil && (!info.Mode().IsRegular() || info.Size() == 0) {
		err = errors.New("invalid model")
	}
	check("Whisper model", err, false)
	info, err = os.Stat(projectsRoot())
	if err == nil && !info.IsDir() {
		err = errors.New("not a directory")
	}
	check("Project directory", err, false)
	fmt.Fprintln(w, "Check sign-in separately with codex login status.")
	return ok
}
