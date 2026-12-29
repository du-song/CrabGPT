package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

var noRelease = errors.New("no local release")
var badRelease = errors.New("untrusted local release")

// Only the explicit typed command can apply a local build. Never accept a path,
// URL, command or payload supplied through WhatsApp. The digest detects damaged
// or incomplete staging; the local operator and private directory are trusted.
func trustedPath(path string, dir bool) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm()&0022 != 0 || info.IsDir() != dir || !dir && !info.Mode().IsRegular() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
func digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func inspectRelease(root string) (string, error) {
	dir := filepath.Join(root, ".state", "release")
	staged := filepath.Join(dir, "bridge")
	manifest := filepath.Join(dir, "sha256")
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return "", noRelease
	}
	for _, p := range []string{root, filepath.Join(root, ".state"), dir} {
		if !trustedPath(p, true) {
			return "", badRelease
		}
	}
	if !trustedPath(staged, false) || !trustedPath(manifest, false) {
		return "", badRelease
	}
	stat, err := os.Lstat(staged)
	if err != nil || stat.Mode().Perm()&0100 == 0 || stat.Size() > 150<<20 {
		return "", badRelease
	}
	expected, err := os.ReadFile(manifest)
	if err != nil {
		return "", badRelease
	}
	sum, err := digest(staged)
	if err != nil || sum != strings.TrimSpace(string(expected)) {
		return "", badRelease
	}
	info, err := buildinfo.ReadFile(staged)
	if err != nil || info.Path != "local/whatsapp-self-chat" || info.Main.Path != "local/whatsapp-self-chat" {
		return "", badRelease
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["GOOS"] != runtime.GOOS || settings["GOARCH"] != runtime.GOARCH {
		return "", badRelease
	}
	return sum, nil
}
func releaseStatus(root string) string {
	sum, err := inspectRelease(root)
	if err == noRelease {
		return "No staged update."
	}
	if err != nil {
		return "Staged update failed validation."
	}
	if installed, _ := digest(filepath.Join(root, "bridge")); sum == installed {
		return "Already on the staged version."
	}
	return "Update " + sum[:10] + " ready. Type “apply bridge update”."
}
func installRelease(root string) (string, error) {
	sum, err := inspectRelease(root)
	if err != nil {
		return "", err
	}
	dest := filepath.Join(root, "bridge")
	if !trustedPath(dest, false) {
		return "", badRelease
	}
	current, err := digest(dest)
	if err != nil {
		return "", err
	}
	if current == sum {
		return "", noRelease
	}
	tmp, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	prev := filepath.Join(tmp, "previous")
	if err = os.Link(dest, prev); err != nil {
		return "", err
	}
	next := filepath.Join(tmp, "bridge")
	src, err := os.Open(filepath.Join(root, ".state", "release", "bridge"))
	if err != nil {
		return "", err
	}
	defer src.Close()
	dst, err := os.OpenFile(next, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(dst, io.LimitReader(src, 150<<20))
	if err == nil {
		err = dst.Sync()
	}
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if verify, err := digest(next); err != nil || verify != sum || !trustedPath(next, false) {
		return "", badRelease
	}
	if err = os.Rename(prev, filepath.Join(root, "bridge.previous")); err != nil {
		return "", err
	}
	if err = os.Rename(next, dest); err != nil {
		return "", err
	}
	return sum[:10], nil
}
func (b *bridge) applyUpdate(j job, s *sessions) (string, bool) {
	if !j.literal("apply bridge update") {
		return "", false
	}
	if s.current.ID != "" {
		return "Return to ordinary chat before applying an update.", false
	}
	m := b.mail
	if !m.draining.CompareAndSwap(false, true) {
		return "An update is already in progress.", false
	}
	busy := m.count("work", "finished=0") != 0
	if b.tasks != nil {
		b.tasks.mu.Lock()
		busy = busy || len(b.tasks.active) > 0
		b.tasks.mu.Unlock()
	}
	if busy {
		m.draining.Store(false)
		return "Wait for active jobs and scheduled checks to finish, then retry.", false
	}
	version, err := installRelease(".")
	if err != nil {
		m.draining.Store(false)
		if err == noRelease {
			return releaseStatus("."), false
		}
		return "Update rejected. Stage a valid build on the bridge host.", false
	}
	return "Installed bridge " + version + ". Restarting with the saved queue.", true
}
