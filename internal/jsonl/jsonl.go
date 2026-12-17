package jsonl

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BerBai/feishu-bridge-go/internal/filelock"
)

// Store is a small JSONL file helper. Rewrites preserve malformed lines
// byte-for-byte so a damaged historical line cannot destroy later records.
type Store struct{ Path string }

func New(path string) *Store { return &Store{Path: path} }

func (s *Store) ensureParent() error { return os.MkdirAll(filepath.Dir(s.Path), 0o755) }

func readLines(f *os.File) ([]string, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines, scanner.Err()
}

func (s *Store) ReadLines() ([]string, error) {
	if err := s.ensureParent(); err != nil {
		return nil, err
	}
	lock, err := filelock.Acquire(s.Path, false, false)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	return readLines(lock.File())
}

func DecodeLine(line string, v any) bool {
	dec := json.NewDecoder(bytes.NewReader([]byte(line)))
	dec.UseNumber()
	return dec.Decode(v) == nil
}

// Append appends one JSON value under an exclusive lock.
func (s *Store) Append(v any) error {
	if err := s.ensureParent(); err != nil {
		return err
	}
	lock, err := filelock.Acquire(s.Path, true, false)
	if err != nil {
		return err
	}
	defer lock.Release()
	b, err := Marshal(v)
	if err != nil {
		return err
	}
	f := lock.File()
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

// Rewrite gives fn the raw lines. fn returns replacement lines and whether a
// write is needed. The entire read-modify-write cycle is exclusive.
func (s *Store) Rewrite(fn func(lines []string) ([]string, bool, error)) (bool, error) {
	if err := s.ensureParent(); err != nil {
		return false, err
	}
	lock, err := filelock.Acquire(s.Path, true, false)
	if err != nil {
		return false, err
	}
	defer lock.Release()
	lines, err := readLines(lock.File())
	if err != nil {
		return false, err
	}
	out, changed, err := fn(lines)
	if err != nil || !changed {
		return changed, err
	}
	f := lock.File()
	if err := f.Truncate(0); err != nil {
		return false, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	w := bufio.NewWriter(f)
	for _, line := range out {
		if _, err := w.WriteString(line); err != nil {
			return false, err
		}
		if err := w.WriteByte('\n'); err != nil {
			return false, err
		}
	}
	if err := w.Flush(); err != nil {
		return false, err
	}
	return true, f.Sync()
}

func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

var ErrNotFound = errors.New("not found")
