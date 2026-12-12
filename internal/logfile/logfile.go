package logfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// NewRunPath returns the path of a run log relative to the log root. Logs are
// sharded by UTC date so retention can remove whole directories later.
func NewRunPath(createdAt time.Time, runID string) string {
	t := createdAt.UTC()
	return filepath.Join(
		fmt.Sprintf("%04d", t.Year()),
		fmt.Sprintf("%02d", t.Month()),
		fmt.Sprintf("%02d", t.Day()),
		runID+".log",
	)
}

// Resolve joins a stored relative log path with the log root and rejects
// paths that escape the root.
func Resolve(root, rel string) (string, error) {
	if rel == "" {
		return "", errors.New("empty log path")
	}
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("log path %q escapes log directory", rel)
	}
	full := filepath.Join(root, clean)
	check, err := filepath.Rel(root, full)
	if err != nil || check == ".." || strings.HasPrefix(check, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("log path %q escapes log directory", rel)
	}
	return full, nil
}

// Create opens a new run log, creating parent directories with restrictive
// permissions. The caller owns the returned file.
func Create(root, rel string) (*os.File, error) {
	full, err := Resolve(root, rel)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return nil, fmt.Errorf("create log directory: %w", err)
	}
	f, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create log file: %w", err)
	}
	return f, nil
}

// Remove deletes a run log, treating an already-missing file as success.
func Remove(root, rel string) error {
	if rel == "" {
		return nil
	}
	full, err := Resolve(root, rel)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

const maxTailBytes = 4 << 20 // 4 MiB

// TailLines returns at most lines trailing lines from path. It reads at most
// the last 4 MiB of the file; larger files are truncated from the beginning.
func TailLines(path string, lines int) ([]byte, error) {
	if lines <= 0 {
		lines = 200
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	offset := int64(0)
	if size > maxTailBytes {
		offset = size - maxTailBytes
	}
	buf := make([]byte, size-offset)
	if _, err := f.ReadAt(buf, offset); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	// Drop a trailing newline so "a\nb\n" yields ["a","b"] instead of an extra
	// empty line.
	text := strings.TrimSuffix(string(buf), "\n")
	if text == "" {
		return nil, nil
	}
	parts := strings.Split(text, "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return []byte(strings.Join(parts, "\n") + "\n"), nil
}

// TailBytes returns at most n trailing bytes from path.
func TailBytes(path string, n int64) ([]byte, error) {
	if n <= 0 {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	offset := int64(0)
	if size > n {
		offset = size - n
	}
	buf := make([]byte, size-offset)
	if _, err := f.ReadAt(buf, offset); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf, nil
}

// LimitedWriter caps how many bytes are written to the underlying writer. It
// records truncation instead of returning an error, so a chatty task does not
// fail merely because its log exceeded the configured limit.
type LimitedWriter struct {
	mu        sync.Mutex
	w         io.Writer
	limit     int64
	written   int64
	truncated bool
	err       error
}

// NewLimitedWriter creates a writer that writes at most limit bytes to w.
func NewLimitedWriter(w io.Writer, limit int64) *LimitedWriter {
	return &LimitedWriter{w: w, limit: limit}
}

// Write implements io.Writer.
func (l *LimitedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return 0, l.err
	}
	remaining := l.limit - l.written
	if remaining <= 0 {
		l.truncated = true
		return len(p), nil
	}
	if int64(len(p)) > remaining {
		if _, err := l.w.Write(p[:remaining]); err != nil {
			l.err = err
			return 0, err
		}
		l.written += remaining
		l.truncated = true
		return len(p), nil
	}
	n, err := l.w.Write(p)
	l.written += int64(n)
	if err != nil {
		l.err = err
		return n, err
	}
	return n, nil
}

// Written returns the number of bytes written to the underlying writer.
func (l *LimitedWriter) Written() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.written
}

// Truncated reports whether the capped writer dropped data.
func (l *LimitedWriter) Truncated() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.truncated
}

// Err reports the first underlying write error.
func (l *LimitedWriter) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}
