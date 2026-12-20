package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestParseCommand(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantMode  string
		wantDir   string
		wantWidth int
		wantErr   bool
	}{
		{
			name:      "follow flags",
			args:      []string{"follow", "-dir", "/images", "-width", "640"},
			wantMode:  "follow",
			wantDir:   "/images",
			wantWidth: 640,
		},
		{
			name:      "slideshow positional directory",
			args:      []string{"slideshow", "./photos"},
			wantMode:  "slideshow",
			wantDir:   "./photos",
			wantWidth: 1280,
		},
		{name: "unknown mode", args: []string{"watch"}, wantErr: true},
		{name: "multiple directories", args: []string{"follow", "one", "two"}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mode, options, err := parseCommand(test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parseCommand() error = %v, wantErr %v", err, test.wantErr)
			}
			if test.wantErr {
				return
			}
			if mode != test.wantMode || options.dir != test.wantDir || options.width != test.wantWidth {
				t.Fatalf("parseCommand() = (%q, %+v), want mode %q, dir %q, width %d", mode, options, test.wantMode, test.wantDir, test.wantWidth)
			}
		})
	}
}

func TestValidateOptions(t *testing.T) {
	tests := []struct {
		name    string
		options commandOptions
		wantErr bool
	}{
		{name: "valid defaults", options: commandOptions{width: 1280, height: 720, interval: time.Second, quality: 85, addr: ":8080"}},
		{name: "zero width", options: commandOptions{width: 0, height: 720, interval: time.Second, quality: 85, addr: ":8080"}, wantErr: true},
		{name: "zero interval", options: commandOptions{width: 1280, height: 720, quality: 85, addr: ":8080"}, wantErr: true},
		{name: "invalid quality", options: commandOptions{width: 1280, height: 720, interval: time.Second, quality: 101, addr: ":8080"}, wantErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateOptions(test.options)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateOptions() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestNewestImageFrameSelectsMostRecent(t *testing.T) {
	dir := t.TempDir()
	older := filepath.Join(dir, "older.png")
	newer := filepath.Join(dir, "newer.png")
	writeSolidPNG(t, older, color.RGBA{R: 220, A: 255})
	writeSolidPNG(t, newer, color.RGBA{B: 220, A: 255})

	oldTime := time.Now().Add(-time.Hour)
	newTime := time.Now()
	if err := os.Chtimes(older, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newer, newTime, newTime); err != nil {
		t.Fatal(err)
	}

	path, frame, err := newestImageFrame(dir, 32, 32, 85)
	if err != nil {
		t.Fatalf("newestImageFrame() error = %v", err)
	}
	if path != newer {
		t.Fatalf("newestImageFrame() path = %q, want %q", path, newer)
	}
	if len(frame) == 0 {
		t.Fatal("newestImageFrame() returned an empty frame")
	}
}

func TestImageQueuePreservesOrderAndDeduplicates(t *testing.T) {
	queue := newImageQueue()
	for _, path := range []string{"first.png", "second.png", "first.png"} {
		queue.add(path)
	}

	var got []string
	for path := queue.pop(); path != ""; path = queue.pop() {
		got = append(got, path)
	}
	want := []string{"first.png", "second.png"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("queue order = %v, want %v", got, want)
	}
}

func TestFollowWatchesNewSubdirectoriesAndInterruptsInterval(t *testing.T) {
	dir := t.TempDir()
	server := NewSlideServer()
	stop, err := startFollow(server, dir, 32, 32, 85, 10*time.Second)
	if err != nil {
		t.Fatalf("startFollow() error = %v", err)
	}
	defer stop()

	nestedDir := filepath.Join(dir, "new-subdirectory")
	firstPath := filepath.Join(nestedDir, "first.png")
	writeSolidPNG(t, firstPath, color.RGBA{R: 220, A: 255})
	firstFrame := waitForFrame(t, server, func(frame []byte) bool {
		return len(frame) > 0
	})

	secondPath := filepath.Join(nestedDir, "second.png")
	writeSolidPNG(t, secondPath, color.RGBA{B: 220, A: 255})
	secondFrame := waitForFrame(t, server, func(frame []byte) bool {
		return len(frame) > 0 && !bytes.Equal(frame, firstFrame)
	})
	if bytes.Equal(firstFrame, secondFrame) {
		t.Fatal("new image did not replace the currently displayed image")
	}
}

func TestFollowDisplaysQueuedImagesAfterEachInterval(t *testing.T) {
	dir := t.TempDir()
	server := NewSlideServer()
	interval := 350 * time.Millisecond
	stop, err := startFollow(server, dir, 32, 32, 85, interval)
	if err != nil {
		t.Fatalf("startFollow() error = %v", err)
	}
	defer stop()

	firstPath := filepath.Join(dir, "first.png")
	secondPath := filepath.Join(dir, "second.png")
	writeSolidPNG(t, firstPath, color.RGBA{R: 220, A: 255})
	writeSolidPNG(t, secondPath, color.RGBA{B: 220, A: 255})

	firstFrame := waitForFrame(t, server, func(frame []byte) bool {
		return len(frame) > 0
	})
	secondFrame := waitForFrame(t, server, func(frame []byte) bool {
		return len(frame) > 0 && !bytes.Equal(frame, firstFrame)
	})
	if bytes.Equal(firstFrame, secondFrame) {
		t.Fatal("queued image was not displayed after the first image interval")
	}
}

func TestFollowKeepsLatestFrameAfterIntervalWhileDirectoryHasImages(t *testing.T) {
	dir := t.TempDir()
	initialPath := filepath.Join(dir, "initial.png")
	writeSolidPNG(t, initialPath, color.RGBA{R: 220, A: 255})

	server := NewSlideServer()
	interval := 100 * time.Millisecond
	stop, err := startFollow(server, dir, 32, 32, 85, interval)
	if err != nil {
		t.Fatalf("startFollow() error = %v", err)
	}
	defer stop()

	initialFrame := waitForFrame(t, server, func(frame []byte) bool {
		return len(frame) > 0
	})
	time.Sleep(2 * interval)
	frame, _ := server.GetState()
	if !bytes.Equal(frame, initialFrame) {
		t.Fatal("initial frame was cleared after its display interval")
	}

	writeSolidPNG(t, filepath.Join(dir, "new.png"), color.RGBA{B: 220, A: 255})
	newFrame := waitForFrame(t, server, func(frame []byte) bool {
		return len(frame) > 0 && !bytes.Equal(frame, initialFrame)
	})
	if bytes.Equal(initialFrame, newFrame) {
		t.Fatal("new image did not replace the initial frame")
	}

	time.Sleep(2 * interval)
	frame, _ = server.GetState()
	if !bytes.Equal(frame, newFrame) {
		t.Fatal("latest frame was cleared while images remained in the directory")
	}
}

func TestFollowClearsFrameWhenDirectoryBecomesEmpty(t *testing.T) {
	dir := t.TempDir()
	imagePath := filepath.Join(dir, "image.png")
	writeSolidPNG(t, imagePath, color.RGBA{R: 220, A: 255})

	server := NewSlideServer()
	stop, err := startFollow(server, dir, 32, 32, 85, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("startFollow() error = %v", err)
	}
	defer stop()

	waitForFrame(t, server, func(frame []byte) bool {
		return len(frame) > 0
	})
	if err := os.Remove(imagePath); err != nil {
		t.Fatalf("remove image: %v", err)
	}

	blank, err := blankJPEG(32, 32, 85)
	if err != nil {
		t.Fatalf("blankJPEG() error = %v", err)
	}
	waitForFrame(t, server, func(frame []byte) bool {
		return bytes.Equal(frame, blank)
	})
}

func writeSolidPNG(t *testing.T, path string, fill color.Color) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, fill)
		}
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, img); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitForFrame(t *testing.T, server *MJPEGServer, match func([]byte) bool) []byte {
	t.Helper()
	timeout := time.NewTimer(3 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		frame, _ := server.GetState()
		if match(frame) {
			return append([]byte(nil), frame...)
		}
		select {
		case <-timeout.C:
			t.Fatal("timed out waiting for expected frame")
		case <-ticker.C:
		}
	}
}
