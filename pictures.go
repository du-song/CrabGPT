package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

const maxPhotoBytes = 16 << 20
const imageCaption = replyPrefix + "Generated image"

func allowedPhoto(m *waE2E.ImageMessage) bool {
	return m != nil && !m.GetViewOnce() && !m.GetContextInfo().GetIsForwarded()
}

func inspectPhoto(data []byte) (image.Config, string, error) {
	if len(data) > maxPhotoBytes {
		return image.Config{}, "", errors.New("image too large")
	}
	c, kind, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (kind != "jpeg" && kind != "png") || c.Width < 1 || c.Height < 1 || c.Width > 16384 || c.Height > 16384 || c.Width*c.Height > 32000000 {
		return image.Config{}, "", errors.New("invalid image dimensions or format")
	}
	return c, kind, nil
}

func (b *bridge) downloadPhoto(ctx context.Context, m *waE2E.ImageMessage) ([]byte, string) {
	if !allowedPhoto(m) || m.GetFileLength() > maxPhotoBytes {
		return nil, "Please send a regular photo under 16 MB."
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	raw, err := b.client.Download(ctx, m)
	if err != nil {
		return nil, "I couldn’t download that photo. Please send it again as a photo with your question in the caption."
	}
	if _, _, err := inspectPhoto(raw); err != nil {
		return nil, "Please send a smaller JPEG or PNG as a WhatsApp photo."
	}
	return raw, ""
}

func preview(src image.Image) []byte {
	r := src.Bounds()
	w, h := r.Dx(), r.Dy()
	scale := max(1, (max(w, h)+95)/96)
	thumb := image.NewRGBA(image.Rect(0, 0, max(1, w/scale), max(1, h/scale)))
	for y := 0; y < thumb.Bounds().Dy(); y++ {
		for x := 0; x < thumb.Bounds().Dx(); x++ {
			thumb.Set(x, y, src.At(r.Min.X+x*scale, r.Min.Y+y*scale))
		}
	}
	var buf bytes.Buffer
	if jpeg.Encode(&buf, thumb, &jpeg.Options{Quality: 75}) != nil {
		return nil
	}
	return buf.Bytes()
}

// WhatsApp receives a JPEG with a small inline preview, never a local path.
func preparePhoto(data []byte) ([]byte, *waE2E.ImageMessage, error) {
	c, _, err := inspectPhoto(data)
	if err != nil {
		return nil, nil, err
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}
	if op, ok := src.(interface{ Opaque() bool }); !ok || !op.Opaque() {
		white := image.NewRGBA(src.Bounds())
		draw.Draw(white, white.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(white, white.Bounds(), src, src.Bounds().Min, draw.Over)
		src = white
	}
	var buf bytes.Buffer
	if err = jpeg.Encode(&buf, src, &jpeg.Options{Quality: 94}); err != nil {
		return nil, nil, err
	}
	if buf.Len() > maxPhotoBytes {
		return nil, nil, errors.New("image exceeds upload limit")
	}
	mime, caption := "image/jpeg", imageCaption
	w, h := uint32(c.Width), uint32(c.Height)
	return buf.Bytes(), &waE2E.ImageMessage{Caption: &caption, Mimetype: &mime, Width: &w, Height: &h, JPEGThumbnail: preview(src)}, nil
}

func (b *bridge) uploadPhoto(ctx context.Context, j job, data []byte) (*waE2E.ImageMessage, error) {
	payload, img, err := preparePhoto(data)
	if err != nil {
		return nil, err
	}
	if j.to.Server != types.GroupServer || !b.allowed(ctx, j) {
		return nil, errors.New("group unavailable")
	}
	upload, err := b.client.Upload(ctx, payload, whatsmeow.MediaImage)
	if err != nil {
		return nil, err
	}
	img.URL = &upload.URL
	img.DirectPath = &upload.DirectPath
	img.MediaKey = upload.MediaKey
	img.FileEncSHA256 = upload.FileEncSHA256
	img.FileSHA256 = upload.FileSHA256
	img.FileLength = &upload.FileLength
	return img, nil
}

func (b *bridge) sendPhoto(ctx context.Context, j job, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	img, err := b.uploadPhoto(ctx, j, data)
	if err != nil {
		return err
	}
	return b.deliverPhoto(ctx, j, img)
}

func (b *bridge) deliverPhoto(ctx context.Context, j job, img *waE2E.ImageMessage) error {

	if !b.allowed(ctx, j) {
		return errors.New("group unavailable")
	}
	if quoted := j.replyContext(); quoted != nil {
		img.ContextInfo = quoted
	}
	_, err := b.client.SendMessage(ctx, j.to, &waE2E.Message{ImageMessage: img}, whatsmeow.SendRequestExtra{ID: j.outID})
	return err
}
