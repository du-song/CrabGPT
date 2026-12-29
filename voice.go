package main

import (
	"bytes"
	"context"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

func (b *bridge) voiceText(ctx context.Context, m *waE2E.AudioMessage) (string, string) {
	if m.GetSeconds() > 180 || m.GetFileLength() > 8<<20 {
		return "", "Please send a voice note of three minutes or less."
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	data, err := b.client.Download(ctx, m)
	if err == nil && len(data) > 0 && len(data) <= 8<<20 {
		if text := transcribe(ctx, data); text != "" {
			return text, ""
		}
	}
	return "", "I couldn’t transcribe that voice note. Please retry or type your question."
}

// Keep both the WhatsApp audio and decoded waveform off disk.
func transcribe(ctx context.Context, data []byte) string {
	threads, err := voiceThreads(runtime.GOMAXPROCS(0))
	if err != nil {
		return ""
	}
	ffmpeg, err := tool("ffmpeg")
	if err != nil {
		return ""
	}
	whisper, err := tool("whisper-cli")
	if err != nil || speechSlots.acquire(ctx) != nil {
		return ""
	}
	defer speechSlots.release()
	decoder := exec.CommandContext(ctx, ffmpeg, "-loglevel", "error", "-nostdin", "-protocol_whitelist", "pipe", "-f", "ogg", "-i", "pipe:0", "-t", "180", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-f", "wav", "pipe:1")
	decoder.Stdin = bytes.NewReader(data)
	wav, err := decoder.Output()
	if err != nil || len(wav) < 3200 {
		return ""
	}
	model := exec.CommandContext(ctx, whisper, "-m", voiceModel(), "-l", "auto", "-t", strconv.Itoa(threads), "-nt", "-np", "-of", "/dev/null", "-f", "-")
	model.Stdin = bytes.NewReader(wav)
	text, err := model.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(text))
}
