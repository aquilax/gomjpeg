package main

import (
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"
)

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

func runSlideshow(server *MJPEGServer, baseDir string, width, height, quality int, interval time.Duration, reloadCh <-chan os.Signal) {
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
