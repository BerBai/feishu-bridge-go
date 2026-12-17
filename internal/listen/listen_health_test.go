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

// 自退/停机时等 SDK Start 返回必须有界：连接已死时收尾可能不返回，
// 无界等待会让进程卡在退出路径上、看门狗的 SIGTERM 也救不回来。
func TestWaitStartErrTimeout(t *testing.T) {
	ready := make(chan error, 1)
	ready <- nil
	if !waitStartErrTimeout(ready, time.Second) {
		t.Fatal("Start 已返回时应立即通过")
	}
	never := make(chan error)
	start := time.Now()
	if waitStartErrTimeout(never, 30*time.Millisecond) {
		t.Fatal("Start 不返回时应超时")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("超时等待不应明显超过阈值，elapsed=%v", elapsed)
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

// 2026-12-18 凌晨回归：连接整夜安静（无事件）但 pong 流量正常时不得自退；
// 真正假 connected（入站字节停滞超 600 秒）必须自退，且不依赖 SDK 回调。
func TestSelfExitOnStaleInboundFrame(t *testing.T) {
	stale := &Runner{wsLastRead: func() time.Time { return time.Now().Add(-601 * time.Second) }}
	if got := stale.selfExitReason(); got != "no_inbound_frame_over_600s" {
		t.Fatalf("入站字节停滞 601s 应自退，got %q", got)
	}
	quiet := &Runner{wsLastRead: func() time.Time { return time.Now().Add(-130 * time.Second) }}
	if got := quiet.selfExitReason(); got != "" {
		t.Fatalf("安静但 pong 正常（130s 前有入站字节）不应自退，got %q", got)
	}
	never := &Runner{wsLastRead: func() time.Time { return time.Time{} }}
	if got := never.selfExitReason(); got != "" {
		t.Fatalf("从未拨通时帧判活应跳过（由非连接计时兜底），got %q", got)
	}
	// 已在非连接计时中时优先报非连接原因，不被帧判活抢占。
	both := &Runner{
		notConnectedSince: time.Now().Add(-200 * time.Second),
		wsLastRead:        func() time.Time { return time.Now().Add(-900 * time.Second) },
	}
	if got := both.selfExitReason(); got != "not_connected_over_120s" {
		t.Fatalf("非连接超时应优先，got %q", got)
	}
}
