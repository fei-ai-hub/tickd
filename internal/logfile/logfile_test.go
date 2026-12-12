package logfile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLimitedWriterCapsAndMarksTruncated(t *testing.T) {
	var buf bytes.Buffer
	w := NewLimitedWriter(&buf, 5)
	n, err := w.Write([]byte("hello world"))
	if err != nil || n != 11 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := buf.String(); got != "hello" {
		t.Fatalf("got %q", got)
	}
	if !w.Truncated() {
		t.Fatal("expected truncation")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestLimitedWriterReportsError(t *testing.T) {
	w := NewLimitedWriter(failingWriter{}, 100)
	if _, err := w.Write([]byte("x")); err == nil {
		t.Fatal("expected write error")
	}
	if w.Err() == nil {
		t.Fatal("expected Err to expose the write failure")
	}
}

func TestTailLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := TailLines(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "two\nthree\n" {
		t.Fatalf("got %q", data)
	}
}

func TestResolveRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	if _, err := Resolve(root, "../escape.log"); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
	if _, err := Resolve(root, "/etc/passwd"); err == nil {
		t.Fatal("expected absolute path to be rejected")
	}
}

func TestNewRunPath(t *testing.T) {
	created := time.Date(2026, 12, 12, 1, 2, 3, 0, time.UTC)
	got := NewRunPath(created, "run-id")
	want := filepath.Join("2026", "12", "12", "run-id.log")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !strings.Contains(got, "run-id.log") {
		t.Fatal("missing run id")
	}
}
