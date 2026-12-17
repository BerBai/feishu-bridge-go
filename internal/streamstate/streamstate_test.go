package streamstate

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

func testThresholds() Thresholds {
	return Thresholds{WarnAfter: 300 * time.Second, StuckAfter: 600 * time.Second, HeartbeatStale: 120 * time.Second, StuckHeartbeat: 300 * time.Second}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "streams.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func createTestStream(t *testing.T, s *Store) *Stream {
	t.Helper()
	st, err := s.Create("oc_test", "om_inbox", "om_stream", "测试任务", json.RawMessage(`{"schema":"2.0"}`), "hash0")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestEvaluateTable(t *testing.T) {
	th := testThresholds()
	base := 1_000_000.0
	mk := func(progressAge, heartbeatAge float64, quietUntil float64) *Stream {
		return &Stream{ID: "s1", CreatedAt: base - 3600, LastProgressAt: base - progressAge, LastHeartbeatAt: base - heartbeatAge, QuietUntil: quietUntil}
	}
	cases := []struct {
		name      string
		st        *Stream
		wantLevel int
		wantSlow  bool
	}{
		{"正常推进", mk(60, 60, 0), 0, false},
		{"边界 5 分钟整不预警", mk(300, 300, 0), 0, false},
		{"慢但心跳新鲜", mk(360, 30, 0), 0, true},
		{"quiet-until 内豁免", mk(900, 900, base+60), 0, true},
		{"quiet 已过期则预警", mk(360, 360, base-1), 1, false},
		{"预警", mk(360, 360, 0), 1, false},
		{"进展超 10 分钟但心跳未超 5 分钟仍预警", mk(660, 240, 0), 1, false},
		{"卡死", mk(660, 660, 0), 2, false},
		{"心跳新鲜永不卡死", mk(3600, 60, 0), 0, true},
	}
	for _, c := range cases {
		ev := Evaluate(c.st, th, base)
		if ev.Level != c.wantLevel || ev.Slow != c.wantSlow {
			t.Errorf("%s: got level=%d slow=%v, want level=%d slow=%v", c.name, ev.Level, ev.Slow, c.wantLevel, c.wantSlow)
		}
	}
}

func TestEvaluatePhaseAware(t *testing.T) {
	th := testThresholds() // warn 300, stuck 600, hbStale 120, hbStuck 300
	base := 1_000_000.0
	mk := func(phase string, progressAge, heartbeatAge float64) *Stream {
		return &Stream{ID: "s1", Phase: phase, CreatedAt: base - 7200, LastProgressAt: base - progressAge, LastHeartbeatAt: base - heartbeatAge}
	}
	cases := []struct {
		name      string
		st        *Stream
		wantLevel int
		wantSlow  bool
	}{
		// waiting_user: silence is the owner's court, never judged.
		{"等待用户永不卡死", mk("waiting_user", 7200, 7200), 0, true},
		// waiting_subagent/browser: thresholds double (warn 600, stuck 1200).
		{"等子代理 9 分钟仍正常", mk("waiting_subagent", 540, 540), 0, false},
		{"浏览器 15 分钟心跳新鲜为慢", mk("browser", 900, 30), 0, true},
		{"等子代理 15 分钟预警", mk("waiting_subagent", 900, 900), 1, false},
		{"浏览器 25 分钟卡死", mk("browser", 1500, 1500), 2, false},
		// tool/thinking keep base thresholds.
		{"工具 11 分钟卡死", mk("tool", 660, 660), 2, false},
	}
	for _, c := range cases {
		ev := Evaluate(c.st, th, base)
		if ev.Level != c.wantLevel || ev.Slow != c.wantSlow {
			t.Errorf("%s: got level=%d slow=%v, want level=%d slow=%v", c.name, ev.Level, ev.Slow, c.wantLevel, c.wantSlow)
		}
	}
	if ev := Evaluate(mk("waiting_user", 7200, 7200), th, base); !ev.WaitingUser {
		t.Error("waiting_user 应标记 WaitingUser")
	}
}

func TestEvaluateQuietRampAndHeartbeatIndependence(t *testing.T) {
	th := testThresholds()
	base := 1_000_000.0
	// Quiet declared until base-60 (expired 1m ago) after 30m silence:
	// the ramp restarts at the quiet deadline, so this is warn, not
	// instant stuck (old behavior jumped straight to stuck).
	st := &Stream{ID: "s1", CreatedAt: base - 7200, LastProgressAt: base - 1800, LastHeartbeatAt: base - 1800, QuietUntil: base - 60}
	ev := Evaluate(st, th, base)
	if ev.Level != 1 {
		t.Fatalf("quiet 过期 1 分钟应预警而非直接卡死: level=%d eff=%v", ev.Level, ev.EffectiveAge)
	}
	if ev.HeartbeatIndependent {
		t.Fatal("心跳与进展同一时间戳不应算独立心跳")
	}
	// One ramp later (stuck-warn=300s after quiet deadline): stuck.
	ev = Evaluate(st, th, base+300)
	if ev.Level != 2 {
		t.Fatalf("quiet 过期后走完 ramp 应卡死: level=%d eff=%v", ev.Level, ev.EffectiveAge)
	}
	// Independent heartbeat: heartbeat after last progress.
	st2 := &Stream{ID: "s2", CreatedAt: base - 7200, LastProgressAt: base - 900, LastHeartbeatAt: base - 400}
	ev = Evaluate(st2, th, base)
	if !ev.HeartbeatIndependent {
		t.Fatal("进展之后的心跳应算独立心跳")
	}
	if ev.Level != 2 {
		t.Fatalf("独立心跳也停止且进展超阈值应卡死: level=%d", ev.Level)
	}
}

func TestEvaluateLegacyStreamWithoutProgressFields(t *testing.T) {
	// Streams created before this feature have no progress fields; CreatedAt
	// is the baseline so they still get watched.
	st := &Stream{ID: "old", CreatedAt: 1000}
	ev := Evaluate(st, testThresholds(), 1000+660)
	if ev.Level != 2 {
		t.Fatalf("legacy stream: got level=%d want 2", ev.Level)
	}
}

func TestMarkProgressAndHeartbeat(t *testing.T) {
	s := openTestStore(t)
	st := createTestStream(t, s)
	if st.LastProgressAt == 0 || st.LastHeartbeatAt == 0 {
		t.Fatal("Create 应初始化 LastProgressAt/LastHeartbeatAt")
	}
	now := st.CreatedAt + 700 // 700s later: beyond warn threshold
	up, err := s.markProgressAt(st.ID, ProgressUpdate{Round: 3, Phase: "tool", Detail: "查排期", Text: "里程碑", QuietSeconds: 900}, 300*time.Second, now)
	if err != nil {
		t.Fatal(err)
	}
	if up.Round != 3 || up.Phase != "tool" || up.Detail != "查排期" || up.ProgressText != "里程碑" {
		t.Fatalf("progress 字段未落盘: %+v", up)
	}
	if up.LastProgressAt != now || up.LastHeartbeatAt != now {
		t.Fatal("progress 应同时刷新心跳")
	}
	if up.QuietUntil != now+900 {
		t.Fatalf("quiet-until 未设置: %v", up.QuietUntil)
	}
	// Long gap without ever entering warn/stuck records no recovery: a
	// pending RecoveredAt here would later be consumed as a false recovery.
	if up.RecoveredAt != 0 {
		t.Fatalf("未进预警的长间隔不应记录恢复: recovered_at=%v", up.RecoveredAt)
	}
	// Heartbeat refreshes liveness only, never progress.
	hb, err := s.markHeartbeatAt(st.ID, 0, now+120)
	if err != nil {
		t.Fatal(err)
	}
	if hb.LastHeartbeatAt != now+120 || hb.LastProgressAt != now {
		t.Fatalf("heartbeat 不应刷新进展时间: %+v", hb)
	}
	// After entering warn, a long-gap progress does record the recovery.
	if err := s.setWatchStateAt(st.ID, 1, false, now+200); err != nil {
		t.Fatal(err)
	}
	upR, err := s.markProgressAt(st.ID, ProgressUpdate{Round: 4}, 300*time.Second, now+700)
	if err != nil {
		t.Fatal(err)
	}
	if upR.RecoveredAt != now+700 || upR.RecoveredGapSeconds != 700 {
		t.Fatalf("预警后恢复间隔未记录: recovered_at=%v gap=%v", upR.RecoveredAt, upR.RecoveredGapSeconds)
	}
	// Short gap progress does not record recovery.
	up2, err := s.markProgressAt(st.ID, ProgressUpdate{Round: 4}, 300*time.Second, now+880)
	if err != nil {
		t.Fatal(err)
	}
	if up2.RecoveredAt != now+700 {
		t.Fatalf("短间隔不应刷新 RecoveredAt: %v", up2.RecoveredAt)
	}
	if up2.Round != 4 || up2.Phase != "tool" {
		t.Fatalf("空 phase 应保留旧值: %+v", up2)
	}
}

func TestMarkProgressClosedStreamFails(t *testing.T) {
	s := openTestStore(t)
	st := createTestStream(t, s)
	if err := s.Close(st.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkProgress(st.ID, ProgressUpdate{Round: 1}, time.Minute); err == nil {
		t.Fatal("已关闭的流应拒绝 progress")
	}
	if _, err := s.MarkHeartbeat(st.ID, 0); err == nil {
		t.Fatal("已关闭的流应拒绝 heartbeat")
	}
}

func TestWatchStateTransitions(t *testing.T) {
	s := openTestStore(t)
	st := createTestStream(t, s)
	if err := s.setWatchStateAt(st.ID, 1, false, 2000); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(st.ID)
	if got.StuckLevel != 1 || got.StuckSince != 2000 {
		t.Fatalf("进预警应 stamp StuckSince: %+v", got)
	}
	if err := s.setWatchStateAt(st.ID, 2, false, 2300); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get(st.ID)
	if got.StuckSince != 2000 {
		t.Fatalf("预警→卡死应保留 StuckSince: %v", got.StuckSince)
	}
	if err := s.setWatchStateAt(st.ID, 0, true, 2400); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get(st.ID)
	if !got.Slow || got.StuckSince != 2000 {
		t.Fatalf("慢状态保留 StuckSince: %+v", got)
	}
	if err := s.setWatchStateAt(st.ID, 0, false, 2500); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Get(st.ID)
	if got.StuckSince != 0 || got.Slow {
		t.Fatalf("恢复正常应清 StuckSince: %+v", got)
	}
}

func TestListOpenAndPersistence(t *testing.T) {
	s := openTestStore(t)
	a := createTestStream(t, s)
	if _, err := s.Create("oc_test", "om2", "om_stream2", "二号", json.RawMessage(`{}`), "h"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(a.ID); err != nil {
		t.Fatal(err)
	}
	open := s.ListOpen()
	if len(open) != 1 || open[0].ID != "om_stream2" {
		t.Fatalf("ListOpen 应排除已关闭: %+v", open)
	}
	// Reload from disk: new fields survive.
	s2, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s2.Get("om_stream2")
	if !ok || got.LastProgressAt == 0 {
		t.Fatalf("重载后字段丢失: %+v", got)
	}
}

func TestCloseByInbox(t *testing.T) {
	s := openTestStore(t)
	a := createTestStream(t, s) // inbox om_inbox
	if _, err := s.Create("oc_test", "om_inbox", "om_stream_same_inbox", "同收件二号", json.RawMessage(`{}`), "h"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("oc_test", "om_other", "om_stream_other", "其他收件", json.RawMessage(`{}`), "h"); err != nil {
		t.Fatal(err)
	}
	if n := s.CloseByInbox("om_inbox"); n != 2 {
		t.Fatalf("应关闭 2 条同收件流: %d", n)
	}
	if got, _ := s.Get(a.ID); !got.Closed {
		t.Fatal("同收件流应已关闭")
	}
	if got, _ := s.Get("om_stream_other"); got.Closed {
		t.Fatal("其他收件的流不应被关闭")
	}
	if n := s.CloseByInbox("om_inbox"); n != 0 {
		t.Fatalf("重复关闭应为 0: %d", n)
	}
	if n := s.CloseByInbox(""); n != 0 {
		t.Fatalf("空收件应为 0: %d", n)
	}
}

func TestMarkStreamAction(t *testing.T) {
	s := openTestStore(t)
	st := createTestStream(t, s)
	if err := s.MarkStreamAction(st.ID, "retry"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(st.ID)
	if got.RetryRequestedAt == 0 {
		t.Fatal("retry 应记录时间")
	}
	if err := s.MarkStreamAction(st.ID, "bogus"); err == nil {
		t.Fatal("未知 action 应报错")
	}
}
