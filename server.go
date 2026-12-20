package main

import (
	"fmt"
	"net/http"
	"sync"
	"time"
)

// MJPEGServer manages the active JPEG frame and notifies connected VLC clients.
type MJPEGServer struct {
	mu           sync.RWMutex
	currentFrame []byte
	notify       chan struct{}
}

func NewSlideServer() *MJPEGServer {
	return &MJPEGServer{
		notify: make(chan struct{}),
	}
}

func (s *MJPEGServer) UpdateFrame(data []byte) {
	s.mu.Lock()
	s.currentFrame = data
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
}

func (s *MJPEGServer) GetState() ([]byte, <-chan struct{}) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.currentFrame, s.notify
}

func (s *MJPEGServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "close")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	keepAlive := time.NewTicker(time.Second)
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
