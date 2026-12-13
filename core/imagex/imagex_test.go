package imagex

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func makePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: uint8(x), B: uint8(y), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestResizePNGKeepsFormat(t *testing.T) {
	out, contentType, err := Resize(makePNG(t, 200, 100), Options{MaxWidth: 100, MaxHeight: 100})
	if err != nil {
		t.Fatalf("Resize: %v", err)
	}
	if contentType != "image/png" {
		t.Fatalf("contentType = %s", contentType)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || format != "png" {
		t.Fatalf("decode: %v %s", err, format)
	}
	if cfg.Width != 100 || cfg.Height != 50 {
		t.Fatalf("size = %dx%d, want 100x50", cfg.Width, cfg.Height)
	}
}

func TestResizeJPEGAndNoUpscale(t *testing.T) {
	out, contentType, err := Resize(makeJPEG(t, 200, 100), Options{MaxWidth: 80})
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "image/jpeg" {
		t.Fatalf("contentType = %s", contentType)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(out))
	if cfg.Width != 80 || cfg.Height != 40 {
		t.Fatalf("size = %dx%d", cfg.Width, cfg.Height)
	}

	out, _, err = Resize(makePNG(t, 50, 50), Options{MaxWidth: 100})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, _ = image.DecodeConfig(bytes.NewReader(out))
	if cfg.Width != 50 || cfg.Height != 50 {
		t.Fatalf("upscaled to %dx%d", cfg.Width, cfg.Height)
	}
}

func TestThumbnail(t *testing.T) {
	out, contentType, err := Thumbnail(makePNG(t, 640, 480), 160)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "image/png" {
		t.Fatalf("contentType = %s", contentType)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(out))
	if cfg.Width != 160 || cfg.Height != 120 {
		t.Fatalf("thumb = %dx%d", cfg.Width, cfg.Height)
	}
}

func TestRejectsInvalidAndOversized(t *testing.T) {
	if _, _, err := Resize([]byte("not an image"), Options{}); err == nil {
		t.Fatal("invalid image should fail")
	}
	if _, _, err := Resize(makePNG(t, 200, 200), Options{MaxPixels: 100}); err == nil {
		t.Fatal("pixel limit should fail")
	}
	if _, _, err := Resize(makePNG(t, 20, 20), Options{MaxSourceBytes: 10}); err == nil {
		t.Fatal("byte limit should fail")
	}
}
