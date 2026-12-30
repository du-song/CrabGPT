package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

//go:embed files.py
var fileHelper string

type attachment struct {
	name string
	data []byte
}

var mimeByExt = map[string]string{
	"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"pdf":  "application/pdf", "csv": "text/csv", "txt": "text/plain", "md": "text/markdown", "png": "image/png",
	"jpg": "image/jpeg", "jpeg": "image/jpeg", "tsv": "text/tab-separated-values", "json": "application/json", "pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation", "mp4": "video/mp4", "ogg": "audio/ogg", "mp3": "audio/mpeg",
}

func fileOperation(ctx context.Context, op, kind string, data []byte) ([]byte, error) {
	if len(data) == 0 || len(data) > 16<<20 {
		return nil, errors.New("invalid file size")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	python, err := tool("python3")
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "bridge-file-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, python, "-I", "-B", "-c", fileHelper, op, kind)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "LANG=C.UTF-8", "PATH=/usr/bin:/bin"}
	if op == "read" && kind == "pdf" {
		if path := os.Getenv("CRAB_TESSDATA"); filepath.IsAbs(path) {
			cmd.Env = append(cmd.Env, "CRAB_TESSDATA="+path, "OMP_THREAD_LIMIT=1")
		}
	}
	cmd.Stdin = bytes.NewReader(data)
	return cmd.Output()
}
func fileKind(name string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
}
func (b *bridge) getUpload(ctx context.Context, m whatsmeow.DownloadableMessage, name string, size uint64) (attachment, string) {
	if size > maxFile {
		return attachment{}, "Please send files up to 16 MiB."
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	raw, err := b.client.Download(ctx, m)
	if err != nil || len(raw) == 0 || len(raw) > maxFile {
		return attachment{}, "I couldn’t download the file. Send it again, up to 16 MiB."
	}
	return attachment{safeFilename(name), raw}, ""
}
func (b *bridge) sendFile(ctx context.Context, j job, f attachment) error {
	if j.to.Server != types.GroupServer || len(f.data) == 0 || len(f.data) > 16<<20 || !b.allowed(ctx, j) {
		return errors.New("invalid delivery")
	}
	mime, ok := mimeByExt[fileKind(f.name)]
	if !ok {
		mime = "application/octet-stream"
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	u, err := b.client.Upload(ctx, f.data, whatsmeow.MediaDocument)
	if err != nil {
		return err
	}
	caption := replyPrefix + f.name
	msg := &waE2E.DocumentMessage{ContextInfo: j.replyContext(), FileName: &f.name, Title: &f.name, Mimetype: &mime, Caption: &caption, URL: &u.URL, DirectPath: &u.DirectPath, MediaKey: u.MediaKey, FileEncSHA256: u.FileEncSHA256, FileSHA256: u.FileSHA256, FileLength: &u.FileLength}
	if !b.allowed(ctx, j) {
		return errors.New("group unavailable")
	}
	_, err = b.client.SendMessage(ctx, j.to, &waE2E.Message{DocumentMessage: msg}, whatsmeow.SendRequestExtra{ID: j.outID})
	return err
}
