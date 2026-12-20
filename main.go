package main

import (
	"bytes"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io/fs"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// SlideServer manages the active JPEG frame and notifies connected VLC clients.
type SlideServer struct {
	mu           sync.RWMutex
	currentFrame []byte
	notify       chan struct{}
}

func NewSlideServer() *SlideServer {
	return &SlideServer{
		notify: make(chan struct{}),
	}
}

func (s *SlideServer) UpdateFrame(data []byte) {
	s.mu.Lock()
	s.currentFrame = data
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
}

func (s *SlideServer) GetState() ([]byte, <-chan struct{}) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentFrame, s.notify
}

func (s *SlideServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "close")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	keepAlive := time.NewTicker(1 * time.Second)
	defer keepAlive.Stop()

	for {
		frame, nextUpdate := s.GetState()

		if len(frame) > 0 {
			header := fmt.Sprintf(
				"--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n",
				len(frame),
			)
			if _, err := w.Write([]byte(header)); err != nil {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			if _, err := w.Write([]byte("\r\n")); err != nil {
				return
			}
			flusher.Flush()
		}

		select {
		case <-r.Context().Done():
			return
		case <-nextUpdate:
		case <-keepAlive.C:
		}
	}
}

func isSupportedImage(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return true
	default:
		return false
	}
}

func findImagesRecursively(baseDir string) ([]string, error) {
	var slides []string
	err := filepath.WalkDir(baseDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			log.Printf("Warning accessing %s: %v", path, err)
			return nil
		}
		if !d.IsDir() && isSupportedImage(path) {
			slides = append(slides, path)
		}
		return nil
	})
	return slides, err
}

// shuffleSlides randomizes the slice in-place and avoids repeating lastShown first.
func shuffleSlides(slides []string, lastShown string) {
	if len(slides) <= 1 {
		return
	}
	rand.Shuffle(len(slides), func(i, j int) {
		slides[i], slides[j] = slides[j], slides[i]
	})
	if lastShown != "" && slides[0] == lastShown {
		swapIdx := 1 + rand.IntN(len(slides)-1)
		slides[0], slides[swapIdx] = slides[swapIdx], slides[0]
	}
}

func prepareFrame(path string, targetW, targetH, quality int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode failed: %w", err)
	}

	srcBounds := src.Bounds()
	srcW := srcBounds.Dx()
	srcH := srcBounds.Dy()
	if srcW == 0 || srcH == 0 {
		return nil, fmt.Errorf("invalid image dimensions")
	}

	scaleW := float64(targetW) / float64(srcW)
	scaleH := float64(targetH) / float64(srcH)
	scale := scaleW
	if scaleH < scaleW {
		scale = scaleH
	}

	newW := int(float64(srcW) * scale)
	newH := int(float64(srcH) * scale)
	offsetX := (targetW - newW) / 2
	offsetY := (targetH - newH) / 2

	canvas := image.NewRGBA(image.Rect(0, 0, targetW, targetH))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.Black}, image.Point{}, draw.Src)

	dstRect := image.Rect(offsetX, offsetY, offsetX+newW, offsetY+newH)
	xdraw.CatmullRom.Scale(canvas, dstRect, src, srcBounds, xdraw.Over, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("jpeg encode failed: %w", err)
	}

	return buf.Bytes(), nil
}

func sleepOrReload(d time.Duration, reloadCh <-chan os.Signal) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return false
	case <-reloadCh:
		return true
	}
}

func runSlideshow(server *SlideServer, baseDir string, width, height, quality int, interval time.Duration, reloadCh <-chan os.Signal) {
	var lastShown string

	for {
		select {
		case <-reloadCh:
		default:
		}

		slides, err := findImagesRecursively(baseDir)
		if err != nil {
			log.Printf("Error walking directory %s: %v", baseDir, err)
			sleepOrReload(2*time.Second, reloadCh)
			continue
		}

		if len(slides) == 0 {
			log.Printf("No supported images found in %s, retrying...", baseDir)
			sleepOrReload(2*time.Second, reloadCh)
			continue
		}

		shuffleSlides(slides, lastShown)
		log.Printf("Loaded and shuffled %d slides from %s", len(slides), baseDir)

		for _, slidePath := range slides {
			frameBytes, err := prepareFrame(slidePath, width, height, quality)
			if err != nil {
				log.Printf("Skipping %s: %v", slidePath, err)
				continue
			}

			relPath, _ := filepath.Rel(baseDir, slidePath)
			log.Printf("Broadcasting [%dx%d]: %s", width, height, relPath)
			server.UpdateFrame(frameBytes)
			lastShown = slidePath

			if sleepOrReload(interval, reloadCh) {
				log.Println("Received SIGHUP: reloading and reshuffling image list...")
				break
			}
		}
	}
}

func main() {
	dirFlag := flag.String("dir", "./slides", "Base directory to recursively scan for images")
	widthFlag := flag.Int("width", 1280, "Output stream width in pixels (default 720p)")
	heightFlag := flag.Int("height", 720, "Output stream height in pixels (default 720p)")
	intervalFlag := flag.Duration("interval", 5*time.Second, "Duration to display each slide")
	qualityFlag := flag.Int("quality", 85, "JPEG output quality (1-100)")
	addrFlag := flag.String("addr", ":8080", "HTTP listen address")
	flag.Parse()

	baseDir := *dirFlag
	if flag.NArg() > 0 {
		baseDir = flag.Arg(0)
	}

	info, err := os.Stat(baseDir)
	if err != nil || !info.IsDir() {
		log.Fatalf("Invalid directory %q: %v", baseDir, err)
	}

	reloadCh := make(chan os.Signal, 1)
	signal.Notify(reloadCh, syscall.SIGHUP)

	server := NewSlideServer()
	go runSlideshow(server, baseDir, *widthFlag, *heightFlag, *qualityFlag, *intervalFlag, reloadCh)

	http.Handle("/stream.mjpeg", server)

	log.Printf("PID %d running (send `kill -HUP %d` to reload images)", os.Getpid(), os.Getpid())
	log.Printf("Open http://localhost%s/stream.mjpeg in VLC", *addrFlag)
	log.Fatal(http.ListenAndServe(*addrFlag, nil))
}
