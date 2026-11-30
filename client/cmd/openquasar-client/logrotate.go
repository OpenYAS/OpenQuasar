package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// boundedLogFile is a mutex-protected log writer keeping at most one rotated
// "<path>.prev" backup so long-running daemon logs remain strictly bounded on flash.
type boundedLogFile struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	f        *os.File
	size     int64
}

func openBoundedLogFile(path string, maxBytes int64) (*boundedLogFile, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	w := &boundedLogFile{
		path:     path,
		maxBytes: maxBytes,
	}
	if err := w.openLocked(); err != nil {
		return nil, err
	}
	if maxBytes > 0 && w.size >= maxBytes {
		_ = w.rotateLocked()
	}
	return w, nil
}

func (w *boundedLogFile) openLocked() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	w.f = f
	w.size = info.Size()
	return nil
}

func (w *boundedLogFile) rotateLocked() error {
	if w.f != nil {
		_ = w.f.Close()
		w.f = nil
	}
	prev := w.path + ".prev"
	_ = os.Remove(prev)
	if err := os.Rename(w.path, prev); err != nil && !os.IsNotExist(err) {
		// Fall back to opening/truncating active log so logging never stalls.
		if f, oerr := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); oerr == nil {
			w.f = f
			w.size = 0
			return nil
		}
		return fmt.Errorf("rotate %s: %w", w.path, err)
	}
	return w.openLocked()
}

func (w *boundedLogFile) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return 0, os.ErrClosed
	}
	if w.maxBytes > 0 && w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *boundedLogFile) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}
