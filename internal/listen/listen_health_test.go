package listen

import (
	"testing"
	"time"
)

// 2026-12-17 71 分钟断线回归：SDK 重连重试反复触发 OnReconnecting，
// 旧实现每次都重置计时，自退永不触发。新实现只在首次离开 connected 时打点。
func TestNotConnectedTimerNotResetByRepeatedCallbacks(t *testing.T) {
	r := &Runner{}
	r.mu.Lock()
	r.markNotConnectedLocked()
	first := r.notConnectedSince
	r.mu.Unlock()
	if first.IsZero() {
		t.Fatal("首次 markNotConnectedLocked 应打点")
	}
	time.Sleep(10 * time.Millisecond)
	r.mu.Lock()
	r.markNotConnectedLocked()
	r.markNotConnectedLocked()
	again := r.notConnectedSince
	r.mu.Unlock()
	if !again.Equal(first) {
		t.Fatalf("重复回调不得重置计时：first=%v again=%v", first, again)
	}
}

func TestSelfExitAfterNotConnected120s(t *testing.T) {
	r := &Runner{notConnectedSince: time.Now().Add(-121 * time.Second)}
	if got := r.selfExitReason(); got != "not_connected_over_120s" {
		t.Fatalf("非 connected 超 120s 应自退，got %q", got)
	}
	r2 := &Runner{notConnectedSince: time.Now().Add(-30 * time.Second)}
	if got := r2.selfExitReason(); got != "" {
		t.Fatalf("非 connected 30s 不应自退，got %q", got)
	}
	r3 := &Runner{}
	if got := r3.selfExitReason(); got != "" {
		t.Fatalf("connected 状态不应自退，got %q", got)
	}
}
