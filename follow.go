package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/fsnotify/fsnotify"
)

const (
	followSettleDelay  = 150 * time.Millisecond
	followPollInterval = 50 * time.Millisecond
)

type imageQueue struct {
	paths  []string
	queued map[string]struct{}
}

func newImageQueue() *imageQueue {
	return &imageQueue{queued: make(map[string]struct{})}
}

func (q *imageQueue) add(path string) bool {
	if _, exists := q.queued[path]; exists {
		return false
	}
	q.paths = append(q.paths, path)
	q.queued[path] = struct{}{}
	return true
}

func (q *imageQueue) pop() string {
	if len(q.paths) == 0 {
		return ""
	}
	path := q.paths[0]
	q.paths = q.paths[1:]
	delete(q.queued, path)
	return path
}

func addWatchTree(watcher *fsnotify.Watcher, root string) (int, error) {
	watched := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			log.Printf("Warning: cannot inspect directory %s while adding watches: %v", path, walkErr)
			return nil
		}
		if !entry.IsDir() {
			return nil
		}
		if err := watcher.Add(path); err != nil {
			if path == root {
				return fmt.Errorf("watch directory %s: %w", path, err)
			}
			log.Printf("Warning: cannot watch directory %s: %v", path, err)
			return nil
		}
		watched++
		return nil
	})
	return watched, err
}

func newestImageFrame(baseDir string, width, height, quality int) (string, []byte, error) {
	paths, err := findImagesRecursively(baseDir)
	if err != nil {
		return "", nil, err
	}

	type candidate struct {
		path    string
		modTime time.Time
	}
	candidates := make([]candidate, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			log.Printf("Warning: cannot inspect image %s: %v", path, err)
			continue
		}
		candidates = append(candidates, candidate{path: path, modTime: info.ModTime()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].path < candidates[j].path
		}
		return candidates[i].modTime.After(candidates[j].modTime)
	})

	for _, candidate := range candidates {
		frame, err := prepareFrame(candidate.path, width, height, quality)
		if err != nil {
			log.Printf("Skipping existing image %s: %v", candidate.path, err)
			continue
		}
		return candidate.path, frame, nil
	}
	return "", nil, nil
}

func startFollow(server *MJPEGServer, baseDir string, width, height, quality int, interval time.Duration) (func(), error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create directory watcher: %w", err)
	}

	watched, err := addWatchTree(watcher, baseDir)
	if err != nil {
		watcher.Close()
		return nil, err
	}
	log.Printf("Following %s recursively across %d directories", baseDir, watched)

	initialPath, initialFrame, err := newestImageFrame(baseDir, width, height, quality)
	if err != nil {
		watcher.Close()
		return nil, fmt.Errorf("find initial image in %s: %w", baseDir, err)
	}
	if initialPath == "" {
		log.Printf("No supported images found in %s; waiting for new images", baseDir)
	} else {
		relPath, _ := filepath.Rel(baseDir, initialPath)
		log.Printf("Displaying newest existing image [%dx%d]: %s", width, height, relPath)
		server.UpdateFrame(initialFrame)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runFollow(ctx, watcher, server, baseDir, width, height, quality, interval, initialPath != "")
	}()
	return func() {
		cancel()
		<-done
	}, nil
}

func runFollow(ctx context.Context, watcher *fsnotify.Watcher, server *MJPEGServer, baseDir string, width, height, quality int, interval time.Duration, hasInitialImage bool) {
	defer watcher.Close()

	pending := make(map[string]time.Time)
	queue := newImageQueue()
	ticker := time.NewTicker(followPollInterval)
	defer ticker.Stop()

	var displayTimer *time.Timer
	var displayTimerC <-chan time.Time
	if hasInitialImage {
		displayTimer = time.NewTimer(interval)
		displayTimerC = displayTimer.C
	}
	if displayTimer != nil {
		defer displayTimer.Stop()
	}

	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-watcher.Events:
			if !ok {
				log.Printf("Directory watcher stopped while following %s", baseDir)
				return
			}
			handleFollowEvent(watcher, event, pending)
		case err, ok := <-watcher.Errors:
			if !ok {
				log.Printf("Directory watcher error channel closed while following %s", baseDir)
				return
			}
			log.Printf("Directory watcher error while following %s: %v", baseDir, err)
		case now := <-ticker.C:
			ready := settledImages(pending, now)
			for _, path := range ready {
				if queue.add(path) {
					log.Printf("Queued new image %s (queue depth %d)", path, len(queue.paths))
				}
			}
			if len(ready) > 0 && displayQueuedImage(server, queue, baseDir, width, height, quality) {
				if displayTimer == nil {
					displayTimer = time.NewTimer(interval)
				} else {
					resetTimer(displayTimer, interval)
				}
				displayTimerC = displayTimer.C
			}
		case <-displayTimerC:
			if displayQueuedImage(server, queue, baseDir, width, height, quality) {
				resetTimer(displayTimer, interval)
				displayTimerC = displayTimer.C
				continue
			}
			images, err := findImagesRecursively(baseDir)
			if err != nil {
				log.Printf("Unable to check images while following %s: %v", baseDir, err)
				resetTimer(displayTimer, interval)
				displayTimerC = displayTimer.C
				continue
			}
			if len(images) > 0 {
				resetTimer(displayTimer, interval)
				displayTimerC = displayTimer.C
				continue
			}
			displayTimerC = nil
			blank, err := blankJPEG(width, height, quality)
			if err != nil {
				log.Printf("Unable to clear follow frame: %v", err)
				continue
			}
			server.UpdateFrame(blank)
			log.Printf("Display interval expired; cleared the follow frame")
		}
	}
}

func handleFollowEvent(watcher *fsnotify.Watcher, event fsnotify.Event, pending map[string]time.Time) {
	path := filepath.Clean(event.Name)
	if event.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
		info, err := os.Stat(path)
		if err == nil && info.IsDir() {
			watched, watchErr := addWatchTree(watcher, path)
			if watchErr != nil {
				log.Printf("Warning: cannot watch new directory %s: %v", path, watchErr)
			} else {
				log.Printf("Watching new directory tree %s (%d directories)", path, watched)
			}
			images, scanErr := findImagesRecursively(path)
			if scanErr != nil {
				log.Printf("Warning: cannot scan new directory tree %s: %v", path, scanErr)
			} else {
				now := time.Now()
				for _, imagePath := range images {
					pending[imagePath] = now
				}
			}
			return
		}
	}

	if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename) == 0 || !isSupportedImage(path) {
		return
	}
	pending[path] = time.Now()
}

func settledImages(pending map[string]time.Time, now time.Time) []string {
	type arrival struct {
		path string
		time time.Time
	}
	var ready []arrival
	for path, eventTime := range pending {
		if now.Sub(eventTime) < followSettleDelay {
			continue
		}
		delete(pending, path)
		info, err := os.Stat(path)
		if err != nil {
			log.Printf("Skipping image event for %s: %v", path, err)
			continue
		}
		if info.IsDir() {
			continue
		}
		ready = append(ready, arrival{path: path, time: eventTime})
	}
	sort.Slice(ready, func(i, j int) bool {
		if ready[i].time.Equal(ready[j].time) {
			return ready[i].path < ready[j].path
		}
		return ready[i].time.Before(ready[j].time)
	})

	paths := make([]string, len(ready))
	for i, item := range ready {
		paths[i] = item.path
	}
	return paths
}

func displayQueuedImage(server *MJPEGServer, queue *imageQueue, baseDir string, width, height, quality int) bool {
	for path := queue.pop(); path != ""; path = queue.pop() {
		frame, err := prepareFrame(path, width, height, quality)
		if err != nil {
			log.Printf("Skipping new image %s: %v", path, err)
			continue
		}
		relPath, _ := filepath.Rel(baseDir, path)
		log.Printf("Displaying new image [%dx%d]: %s", width, height, relPath)
		server.UpdateFrame(frame)
		return true
	}
	return false
}

func resetTimer(timer *time.Timer, interval time.Duration) {
	if timer == nil {
		return
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(interval)
}

func blankJPEG(width, height, quality int) ([]byte, error) {
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, width, height)), &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("encode blank frame: %w", err)
	}
	return buffer.Bytes(), nil
}
