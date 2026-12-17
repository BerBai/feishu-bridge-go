package usage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/filelock"
)

type data struct {
	Month  string         `json:"month"`
	Total  int            `json:"total"`
	ByKind map[string]int `json:"by_kind"`
}

type Tracker struct {
	path string
	mu   sync.Mutex
	d    data
}

func Open(path string) (*Tracker, error) {
	t := &Tracker{path: path, d: data{Month: time.Now().Format("2006-01"), ByKind: map[string]int{}}}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &t.d)
	}
	if t.d.ByKind == nil {
		t.d.ByKind = map[string]int{}
	}
	if t.d.Month != time.Now().Format("2006-01") {
		t.d = data{Month: time.Now().Format("2006-01"), ByKind: map[string]int{}}
	}
	return t, nil
}

func (t *Tracker) Add(kind string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	month := time.Now().Format("2006-01")
	if t.d.Month != month {
		t.d = data{Month: month, ByKind: map[string]int{}}
	}
	t.d.Total++
	t.d.ByKind[kind]++
	_ = t.saveLocked()
}

func (t *Tracker) Snapshot() (string, int, map[string]int) {
	if t == nil {
		return time.Now().Format("2006-01"), 0, map[string]int{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	cp := map[string]int{}
	for k, v := range t.d.ByKind {
		cp[k] = v
	}
	return t.d.Month, t.d.Total, cp
}

func (t *Tracker) saveLocked() error {
	lock, err := filelock.Acquire(t.path, true, false)
	if err != nil {
		return err
	}
	defer lock.Release()
	b, err := json.Marshal(t.d)
	if err != nil {
		return err
	}
	f := lock.File()
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		return err
	}
	return f.Sync()
}
