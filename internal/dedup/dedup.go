package dedup

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/filelock"
)

type entry struct {
	MessageID string  `json:"message_id"`
	TS        float64 `json:"ts"`
}

type Index struct {
	path   string
	window time.Duration
	mu     sync.Mutex
	seen   map[string]float64
}

func Open(path, inboxPath string, window time.Duration) (*Index, error) {
	if window <= 0 {
		window = 24 * time.Hour
	}
	idx := &Index{path: path, window: window, seen: map[string]float64{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	now := float64(time.Now().UnixNano()) / 1e9
	cutoff := now - window.Seconds()
	if f, err := os.Open(path); err == nil {
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			var e entry
			if json.Unmarshal(scanner.Bytes(), &e) == nil && e.MessageID != "" && e.TS >= cutoff {
				idx.seen[e.MessageID] = e.TS
			}
		}
		_ = f.Close()
	}
	// Seed from the current inbox so a first Go run after migration does not
	// re-accept messages already handled by the Python bridge.
	if f, err := os.Open(inboxPath); err == nil {
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			var rec struct {
				MessageID  string  `json:"message_id"`
				ReceivedAt float64 `json:"received_at"`
			}
			if json.Unmarshal(scanner.Bytes(), &rec) == nil && rec.MessageID != "" && rec.ReceivedAt >= cutoff {
				if _, ok := idx.seen[rec.MessageID]; !ok {
					idx.seen[rec.MessageID] = rec.ReceivedAt
				}
			}
		}
		_ = f.Close()
	}
	return idx, idx.Compact()
}

func (i *Index) Seen(messageID string) bool {
	messageID = NormalizeID(messageID)
	if messageID == "" {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	ts, ok := i.seen[messageID]
	if !ok {
		return false
	}
	now := float64(time.Now().UnixNano()) / 1e9
	if ts < now-i.window.Seconds() {
		delete(i.seen, messageID)
		return false
	}
	return true
}

func (i *Index) Add(messageID string) error {
	messageID = NormalizeID(messageID)
	if messageID == "" {
		return nil
	}
	now := float64(time.Now().UnixNano()) / 1e9
	i.mu.Lock()
	defer i.mu.Unlock()
	if ts, ok := i.seen[messageID]; ok && ts >= now-i.window.Seconds() {
		return nil
	}
	lock, err := filelock.Acquire(i.path, true, false)
	if err != nil {
		return err
	}
	defer lock.Release()
	f := lock.File()
	if _, err := f.Seek(0, 2); err != nil {
		return err
	}
	b, _ := json.Marshal(entry{MessageID: messageID, TS: now})
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	i.seen[messageID] = now
	return nil
}

func (i *Index) Compact() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	now := float64(time.Now().UnixNano()) / 1e9
	cutoff := now - i.window.Seconds()
	for id, ts := range i.seen {
		if ts < cutoff {
			delete(i.seen, id)
		}
	}
	lock, err := filelock.Acquire(i.path, true, false)
	if err != nil {
		return err
	}
	defer lock.Release()
	f := lock.File()
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	for id, ts := range i.seen {
		b, _ := json.Marshal(entry{MessageID: id, TS: ts})
		if _, err := w.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	return f.Sync()
}

func NormalizeID(id string) string { return strings.TrimSpace(id) }
