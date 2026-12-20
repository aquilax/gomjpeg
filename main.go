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
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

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

type commandOptions struct {
	dir      string
	width    int
	height   int
	interval time.Duration
	quality  int
	addr     string
}

func parseCommand(args []string) (string, commandOptions, error) {
	if len(args) == 0 {
		return "", commandOptions{}, fmt.Errorf("a command is required")
	}

	mode := args[0]
	if mode != "slideshow" && mode != "follow" {
		return "", commandOptions{}, fmt.Errorf("unknown command %q", mode)
	}

	options := commandOptions{}
	flags := flag.NewFlagSet(mode, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&options.dir, "dir", "./slides", "Base directory to recursively scan for images")
	flags.IntVar(&options.width, "width", 1280, "Output stream width in pixels")
	flags.IntVar(&options.height, "height", 720, "Output stream height in pixels")
	flags.DurationVar(&options.interval, "interval", 5*time.Second, "Duration to display each image")
	flags.IntVar(&options.quality, "quality", 85, "JPEG output quality (1-100)")
	flags.StringVar(&options.addr, "addr", ":8080", "HTTP listen address")

	if err := flags.Parse(args[1:]); err != nil {
		return "", commandOptions{}, err
	}
	if flags.NArg() > 1 {
		return "", commandOptions{}, fmt.Errorf("only one directory argument is allowed")
	}
	if flags.NArg() == 1 {
		options.dir = flags.Arg(0)
	}
	return mode, options, nil
}

func printUsage(w io.Writer, command string) {
	if command == "" {
		fmt.Fprintln(w, "Usage: gomjpeg <slideshow|follow> [options] [directory]")
		fmt.Fprintln(w, "Commands:")
		fmt.Fprintln(w, "  slideshow  Randomly cycle through images in a directory")
		fmt.Fprintln(w, "  follow     Show existing and newly added images in arrival order")
		fmt.Fprintln(w, "Use `gomjpeg <command> -h` for command options.")
		return
	}

	fmt.Fprintf(w, "Usage: gomjpeg %s [options] [directory]\n", command)
	fmt.Fprintln(w, "Options:")
	fmt.Fprintln(w, "  -dir string       Base directory to recursively scan (default \"./slides\")")
	fmt.Fprintln(w, "  -width int        Output stream width in pixels (default 1280)")
	fmt.Fprintln(w, "  -height int       Output stream height in pixels (default 720)")
	fmt.Fprintln(w, "  -interval duration Duration to display each image (default 5s)")
	fmt.Fprintln(w, "  -quality int      JPEG output quality, 1-100 (default 85)")
	fmt.Fprintln(w, "  -addr string      HTTP listen address (default \":8080\")")
	if command == "follow" {
		fmt.Fprintln(w, "Follow mode shows the newest existing image, then queues new images in arrival order.")
		fmt.Fprintln(w, "A new arrival replaces the current image immediately; queued images show for the interval.")
	}
	fmt.Fprintln(w, "Stream endpoint: /stream.mjpeg")
}

func validateOptions(options commandOptions) error {
	if options.width <= 0 || options.height <= 0 {
		return fmt.Errorf("width and height must be positive")
	}
	if options.interval <= 0 {
		return fmt.Errorf("interval must be greater than zero")
	}
	if options.quality < 1 || options.quality > 100 {
		return fmt.Errorf("quality must be between 1 and 100")
	}
	if options.addr == "" {
		return fmt.Errorf("listen address must not be empty")
	}
	return nil
}

func run(args []string) error {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
		printUsage(os.Stdout, "")
		return nil
	}

	command := ""
	if len(args) > 0 && (args[0] == "slideshow" || args[0] == "follow") {
		command = args[0]
	}

	mode, options, err := parseCommand(args)
	if err != nil {
		if err == flag.ErrHelp {
			printUsage(os.Stdout, command)
			return nil
		}
		printUsage(os.Stderr, command)
		return err
	}

	if err := validateOptions(options); err != nil {
		return err
	}

	info, err := os.Stat(options.dir)
	if err != nil {
		return fmt.Errorf("invalid directory %q: %w", options.dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid directory %q: not a directory", options.dir)
	}

	server := NewSlideServer()
	mux := http.NewServeMux()
	mux.Handle("/stream.mjpeg", server)

	var stopFollow func()
	if mode == "slideshow" {
		reloadCh := make(chan os.Signal, 1)
		signal.Notify(reloadCh, syscall.SIGHUP)
		defer signal.Stop(reloadCh)
		go runSlideshow(server, options.dir, options.width, options.height, options.quality, options.interval, reloadCh)
		log.Printf("PID %d running (send `kill -HUP %d` to reload images)", os.Getpid(), os.Getpid())
	} else {
		stopFollow, err = startFollow(server, options.dir, options.width, options.height, options.quality, options.interval)
		if err != nil {
			return err
		}
		defer stopFollow()
		log.Printf("PID %d following images in %s", os.Getpid(), options.dir)
	}

	log.Printf("Open http://localhost%s/stream.mjpeg in VLC", options.addr)
	return http.ListenAndServe(options.addr, mux)
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(2)
	}
}
