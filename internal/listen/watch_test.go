package listen

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/outbox"
	"github.com/BerBai/feishu-bridge-go/internal/streamstate"
)

type watchFixture struct {
	w       *streamWatcher
	streams *streamstate.Store
	outbox  *outbox.Store
	inbox   *inbox.Store
	now     float64
	stream  *streamstate.Stream
}

func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{}
	cfg.Bridge.AllowOpenIDs = []string{"ou_owner"}
	cfg.Stream.WarnAfterSeconds = 300
	cfg.Stream.StuckAfterSeconds = 600
	cfg.Stream.HeartbeatStaleSeconds = 120
	cfg.Stream.StuckHeartbeatSeconds = 300
	cfg.Stream.WatchIntervalSeconds = 15
	cfg.Stream.StuckAlertChat = "oc_owner_p2p"
	streams, err := streamstate.Open(filepath.Join(dir, "streams.json"))
	if err != nil {
		t.Fatal(err)
	}
	ob := outbox.New(filepath.Join(dir, "outbox.jsonl"))
	ib := inbox.New(filepath.Join(dir, "inbox.jsonl"), nil)
	f := &watchFixture{streams: streams, outbox: ob, inbox: ib, now: 1_000_000}
	streams.Now = func() float64 { return f.now }
	f.w = &streamWatcher{cfg: cfg, streams: streams, outbox: ob, inbox: ib, logf: func(string, ...any) {}, now: func() float64 { return f.now }}
	st, err := streams.Create("oc_group", "om_inbox1", "om_stream1", "测试任务", json.RawMessage(`{"schema":"2.0"}`), "h0")
	if err != nil {
		t.Fatal(err)
	}
	f.stream = st
	return f
}

// ageStream moves the fixture clock forward without any progress/heartbeat.
func (f *watchFixture) ageStream(seconds float64) { f.now += seconds }

func (f *watchFixture) outboxRecords(t *testing.T) []*outbox.Record {
	t.Helper()
	recs, err := f.outbox.List()
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func countKind(recs []*outbox.Record, kind, payloadType string) int {
	n := 0
	for _, r := range recs {
		if r.Kind == kind && (payloadType == "" || r.PayloadType == payloadType) {
			n++
		}
	}
	return n
}

func (f *watchFixture) tick() { f.w.tick() }

func (f *watchFixture) reload(t *testing.T) *streamstate.Stream {
	t.Helper()
	st, ok := f.streams.Get(f.stream.ID)
	if !ok {
		t.Fatal("stream gone")
	}
	return st
}

func TestWatchNormalNoRender(t *testing.T) {
	f := newWatchFixture(t)
	f.ageStream(60)
	f.tick()
	if recs := f.outboxRecords(t); len(recs) != 0 {
		t.Fatalf("正常状态不应入队任何更新: %d", len(recs))
	}
}

func TestWatchWarnOnceThenStuckAlertsOnce(t *testing.T) {
	f := newWatchFixture(t)
	f.ageStream(360) // >5m no progress, heartbeat also stale -> warn
	f.tick()
	st := f.reload(t)
	if st.StuckLevel != 1 {
		t.Fatalf("应进预警: level=%d", st.StuckLevel)
	}
	recs := f.outboxRecords(t)
	if countKind(recs, "stream_update", "card") != 1 {
		t.Fatalf("预警应渲染一次卡片: %+v", recs)
	}
	if !strings.Contains(recs[0].Text, "较久无新进展") {
		t.Fatalf("预警卡文案不对: %s", recs[0].Text)
	}
	if strings.Contains(recs[0].Text, "心跳已停止") {
		t.Fatalf("无独立心跳时预警卡不应声称心跳已停止: %s", recs[0].Text)
	}
	// Same state again: no duplicate render, no alert yet.
	f.ageStream(15)
	f.tick()
	if recs := f.outboxRecords(t); len(recs) != 1 {
		t.Fatalf("同状态不应重复渲染: %d", len(recs))
	}
	// Cross into stuck: card + one private alert.
	f.ageStream(300) // total 675s
	f.tick()
	st = f.reload(t)
	if st.StuckLevel != 2 {
		t.Fatalf("应判卡死: level=%d", st.StuckLevel)
	}
	recs = f.outboxRecords(t)
	if countKind(recs, "stream_update", "card") != 2 {
		t.Fatalf("卡死应再渲染一次: %+v", recs)
	}
	alerts := 0
	for _, r := range recs {
		if r.Kind == "progress" && r.ChatID == "oc_owner_p2p" && strings.Contains(r.Text, "已判定卡死") {
			alerts++
		}
	}
	if alerts != 1 {
		t.Fatalf("卡死告警应恰好一次: %d", alerts)
	}
	// Stuck card carries retry/abandon buttons.
	var stuckCard string
	for _, r := range recs {
		if r.Kind == "stream_update" {
			stuckCard = string(r.Card)
		}
	}
	if !strings.Contains(stuckCard, "stream_retry:"+f.stream.ID) || !strings.Contains(stuckCard, "stream_abandon:"+f.stream.ID) {
		t.Fatalf("卡死卡应带重试/放弃按钮: %s", stuckCard)
	}
	// No repeat alert within 10 minutes.
	f.ageStream(300)
	f.tick()
	alerts = 0
	for _, r := range f.outboxRecords(t) {
		if r.Kind == "progress" && strings.Contains(r.Text, "已判定卡死") {
			alerts++
		}
	}
	if alerts != 1 {
		t.Fatalf("10 分钟内不应重复告警: %d", alerts)
	}
	// After 10 minutes: one repeat.
	f.ageStream(400)
	f.tick()
	alerts = 0
	for _, r := range f.outboxRecords(t) {
		if r.Kind == "progress" && strings.Contains(r.Text, "已判定卡死") {
			alerts++
		}
	}
	if alerts != 2 {
		t.Fatalf("10 分钟后应补一条仍卡死告警: %d", alerts)
	}
}

func TestWatchQuietUntilExempts(t *testing.T) {
	f := newWatchFixture(t)
	if _, err := f.streams.MarkProgress(f.stream.ID, streamstate.ProgressUpdate{Round: 1, QuietSeconds: 1800}, 300_000_000_000); err != nil {
		t.Fatal(err)
	}
	f.ageStream(900) // 15m no progress but inside quiet window
	f.tick()
	st := f.reload(t)
	if st.StuckLevel != 0 || !st.Slow {
		t.Fatalf("quiet 内应为慢而非预警/卡死: level=%d slow=%v", st.StuckLevel, st.Slow)
	}
	for _, r := range f.outboxRecords(t) {
		if strings.Contains(r.Text, "已判定卡死") {
			t.Fatal("quiet 内不应告警")
		}
	}
	// Quiet expires and heartbeat is stale: now it may escalate.
	f.now = st.QuietUntil + 700
	f.tick()
	st = f.reload(t)
	st = f.reload(t)
	if st.StuckLevel != 2 {
		t.Fatalf("quiet 过期后应可判卡死: level=%d", st.StuckLevel)
	}
}

func TestWatchHeartbeatKeepsSlowNotStuck(t *testing.T) {
	f := newWatchFixture(t)
	f.ageStream(900)
	if _, err := f.streams.MarkHeartbeat(f.stream.ID, 0); err != nil {
		t.Fatal(err)
	}
	f.ageStream(60) // heartbeat 1m old, progress 16m old
	f.tick()
	st := f.reload(t)
	if st.StuckLevel != 0 || !st.Slow {
		t.Fatalf("心跳新鲜应为慢: level=%d slow=%v", st.StuckLevel, st.Slow)
	}
}

func TestWatchRecoveryNotifiesOnce(t *testing.T) {
	f := newWatchFixture(t)
	f.ageStream(700)
	f.tick() // stuck
	if st := f.reload(t); st.StuckLevel != 2 {
		t.Fatalf("前置条件失败: level=%d", st.StuckLevel)
	}
	before := len(f.outboxRecords(t))
	// Worker reports progress again.
	if _, err := f.streams.MarkProgress(f.stream.ID, streamstate.ProgressUpdate{Round: 5, Detail: "恢复推进"}, 300_000_000_000); err != nil {
		t.Fatal(err)
	}
	f.ageStream(5)
	f.tick()
	st := f.reload(t)
	if st.StuckLevel != 0 || st.Slow {
		t.Fatalf("恢复后应回正常: level=%d slow=%v", st.StuckLevel, st.Slow)
	}
	recs := f.outboxRecords(t)
	recoveryCards, recoveryAlerts := 0, 0
	for _, r := range recs[before:] {
		if r.Kind == "stream_update" && strings.Contains(r.Text, "已恢复") {
			recoveryCards++
		}
		if r.Kind == "progress" && strings.Contains(r.Text, "任务已恢复") {
			recoveryAlerts++
		}
	}
	if recoveryCards != 1 || recoveryAlerts != 1 {
		t.Fatalf("恢复卡/通知应各一次: cards=%d alerts=%d", recoveryCards, recoveryAlerts)
	}
	// Second tick: nothing more.
	f.ageStream(15)
	f.tick()
	if got := len(f.outboxRecords(t)); got != len(recs) {
		t.Fatalf("恢复通知不应重复: before=%d after=%d", len(recs), got)
	}
}

func TestWatchStaleRecoveryDoesNotFlap(t *testing.T) {
	f := newWatchFixture(t)
	f.ageStream(360)
	f.tick() // warn, StuckSince stamped
	if st := f.reload(t); st.StuckLevel != 1 {
		t.Fatalf("前置条件失败: level=%d", st.StuckLevel)
	}
	// Progress arrives (recovery recorded), but the watcher does not tick
	// until that progress is itself stale again.
	f.ageStream(10)
	if _, err := f.streams.MarkProgress(f.stream.ID, streamstate.ProgressUpdate{Round: 2, Detail: "短暂推进"}, 300_000_000_000); err != nil {
		t.Fatal(err)
	}
	f.ageStream(400)
	before := len(f.outboxRecords(t))
	f.tick()
	st := f.reload(t)
	if st.StuckLevel != 1 {
		t.Fatalf("过期恢复不应把预警打回正常: level=%d", st.StuckLevel)
	}
	if st.RecoveryNotifiedAt != st.RecoveredAt {
		t.Fatalf("过期恢复应被静默消费: notified=%v recovered=%v", st.RecoveryNotifiedAt, st.RecoveredAt)
	}
	for _, r := range f.outboxRecords(t)[before:] {
		if strings.Contains(r.Text, "任务已恢复") || strings.Contains(r.Text, "已恢复") {
			t.Fatalf("过期恢复不应发恢复通知/卡片: %s", r.Text)
		}
	}
	// Next tick: still warn, no flap.
	f.ageStream(15)
	f.tick()
	if st := f.reload(t); st.StuckLevel != 1 {
		t.Fatalf("不应抖动: level=%d", st.StuckLevel)
	}
}

func TestWatchSlowProgressThenWarnNoFalseRecovery(t *testing.T) {
	f := newWatchFixture(t)
	f.ageStream(360)
	if _, err := f.streams.MarkHeartbeat(f.stream.ID, 0); err != nil {
		t.Fatal(err)
	}
	f.tick() // Slow: heartbeat fresh, never warned
	if st := f.reload(t); st.StuckLevel != 0 || !st.Slow {
		t.Fatalf("前置条件失败: level=%d slow=%v", st.StuckLevel, st.Slow)
	}
	// Long-gap progress while Slow must not leave a pending recovery.
	if _, err := f.streams.MarkProgress(f.stream.ID, streamstate.ProgressUpdate{Round: 2}, 300_000_000_000); err != nil {
		t.Fatal(err)
	}
	if st := f.reload(t); st.RecoveredAt != 0 {
		t.Fatalf("Slow 状态的进展不应记录恢复: %v", st.RecoveredAt)
	}
	// Now go silent: warn entry must not be followed by a false recovery.
	f.ageStream(360)
	f.tick()
	f.ageStream(15)
	f.tick()
	if st := f.reload(t); st.StuckLevel != 1 {
		t.Fatalf("应停在预警: level=%d", st.StuckLevel)
	}
	for _, r := range f.outboxRecords(t) {
		if strings.Contains(r.Text, "任务已恢复") {
			t.Fatal("不应出现假恢复通知")
		}
	}
}

func TestWatchInboxDoneStopsJudging(t *testing.T) {
	f := newWatchFixture(t)
	if _, err := f.inbox.Append(&inbox.Record{MessageID: "om_inbox1", ChatID: "oc_group", Text: "任务"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.inbox.MarkDone("om_inbox1", "已发送 om_reply：完成"); err != nil {
		t.Fatal(err)
	}
	f.ageStream(700) // would be stuck if still judged
	f.tick()
	st := f.reload(t)
	if !st.Closed {
		t.Fatal("收件已 done 时流应被关闭")
	}
	if recs := f.outboxRecords(t); len(recs) != 0 {
		t.Fatalf("已回复的任务不应再渲染/告警: %+v", recs)
	}
	f.ageStream(700)
	f.tick()
	if recs := f.outboxRecords(t); len(recs) != 0 {
		t.Fatalf("关闭后不应继续判定: %+v", recs)
	}
	if open := f.streams.ListOpen(); len(open) != 0 {
		t.Fatalf("不应有未关闭的流: %d", len(open))
	}
}

func TestWatchWaitingUserNeverStuck(t *testing.T) {
	f := newWatchFixture(t)
	if _, err := f.streams.MarkProgress(f.stream.ID, streamstate.ProgressUpdate{Round: 2, Phase: "waiting_user", Detail: "等确认"}, 300_000_000_000); err != nil {
		t.Fatal(err)
	}
	f.ageStream(3600) // 1h silence while waiting on the owner
	f.tick()
	st := f.reload(t)
	if st.StuckLevel != 0 || !st.Slow {
		t.Fatalf("等待用户不应判卡死: level=%d slow=%v", st.StuckLevel, st.Slow)
	}
	for _, r := range f.outboxRecords(t) {
		if strings.Contains(r.Text, "已判定卡死") {
			t.Fatalf("等待用户不应告警: %s", r.Text)
		}
	}
	found := false
	for _, r := range f.outboxRecords(t) {
		if strings.Contains(r.Text, "等待你确认") {
			found = true
		}
	}
	if !found {
		t.Fatal("等待用户卡片应说明不计超时")
	}
}

func TestWatchRestartGrace(t *testing.T) {
	f := newWatchFixture(t)
	f.ageStream(700)           // would be stuck if judged
	f.w.startedAt = f.now - 60 // watcher restarted 1m ago, progress predates it
	f.tick()
	st := f.reload(t)
	if st.StuckLevel != 0 || !st.Slow {
		t.Fatalf("重启宽限内不应升级判定: level=%d slow=%v", st.StuckLevel, st.Slow)
	}
	for _, r := range f.outboxRecords(t) {
		if strings.Contains(r.Text, "已判定卡死") {
			t.Fatal("宽限内不应告警")
		}
	}
	// Grace over and still silent: judge normally.
	f.now = f.w.startedAt + restartGraceSeconds + 60
	f.tick()
	if st := f.reload(t); st.StuckLevel != 2 {
		t.Fatalf("宽限结束后应判卡死: level=%d", st.StuckLevel)
	}
}

func TestWatchStuckWordingHeartbeatHonesty(t *testing.T) {
	// No independent heartbeat (heartbeat==progress): stuck text must
	// not claim a heartbeat stopped.
	f := newWatchFixture(t)
	f.ageStream(700)
	f.tick()
	for _, r := range f.outboxRecords(t) {
		if strings.Contains(r.Text, "心跳已停止") {
			t.Fatalf("无独立心跳不应声称心跳已停止: %s", r.Text)
		}
	}
	// Independent heartbeat that then stopped: the claim is earned.
	f2 := newWatchFixture(t)
	f2.ageStream(900)
	if _, err := f2.streams.MarkHeartbeat(f2.stream.ID, 0); err != nil {
		t.Fatal(err)
	}
	f2.ageStream(400) // heartbeat 400s old, progress 1300s old
	f2.tick()
	if st := f2.reload(t); st.StuckLevel != 2 {
		t.Fatalf("前置条件失败: level=%d", st.StuckLevel)
	}
	found := false
	for _, r := range f2.outboxRecords(t) {
		if strings.Contains(r.Text, "独立心跳已停止") {
			found = true
		}
	}
	if !found {
		t.Fatal("独立心跳停止时应如实说明")
	}
}

func TestWatchRetryActionSuppressesRepeatAlert(t *testing.T) {
	f := newWatchFixture(t)
	f.ageStream(700)
	f.tick()
	if err := f.streams.MarkStreamAction(f.stream.ID, "retry"); err != nil {
		t.Fatal(err)
	}
	f.ageStream(700) // >10m after first alert
	f.tick()
	alerts := 0
	for _, r := range f.outboxRecords(t) {
		if r.Kind == "progress" && strings.Contains(r.Text, "已判定卡死") {
			alerts++
		}
	}
	if alerts != 1 {
		t.Fatalf("已点重试后不应补告警: %d", alerts)
	}
}

func TestClassifyStreamAction(t *testing.T) {
	if a, id, ok := classifyStreamAction("stream_retry:om_x"); !ok || a != "retry" || id != "om_x" {
		t.Fatalf("retry 解析失败: %s %s %v", a, id, ok)
	}
	if a, id, ok := classifyStreamAction("stream_abandon:om_y"); !ok || a != "abandon" || id != "om_y" {
		t.Fatalf("abandon 解析失败: %s %s %v", a, id, ok)
	}
	if _, _, ok := classifyStreamAction("confirm"); ok {
		t.Fatal("普通按钮不应命中")
	}
	if _, _, ok := classifyStreamAction("stream_retry:"); ok {
		t.Fatal("空 stream id 不应命中")
	}
}

func cardActionEvent(operator, actionValue, messageID string) *callback.CardActionTriggerEvent {
	return &callback.CardActionTriggerEvent{Event: &callback.CardActionTriggerRequest{
		Operator: &callback.Operator{OpenID: operator},
		Context:  &callback.Context{OpenMessageID: messageID, OpenChatID: "oc_group"},
		Action:   &callback.CallBackAction{Tag: "button", Value: map[string]any{"action": actionValue}},
	}}
}

func TestProcessCardActionStreamRouting(t *testing.T) {
	f := newWatchFixture(t)
	r := &Runner{cfg: f.w.cfg, inbox: f.inbox, streams: f.streams, Logf: func(string, ...any) {}}

	// Owner clicks retry: inbox wakes (status new), decision recorded.
	r.processCardAction(nil, cardActionEvent("ou_owner", "stream_retry:"+f.stream.ID, "om_card1"))
	recs, err := f.inbox.ListNew()
	if err != nil || len(recs) != 1 {
		t.Fatalf("owner 点击应产生一条 new 记录: %v %d", err, len(recs))
	}
	rec := recs[0]
	if rec.Kind != "card_action" || rec.CardAction == nil || rec.CardAction.StreamAction != "retry" || rec.CardAction.StreamID != f.stream.ID || rec.CardAction.StreamInboxID != "om_inbox1" {
		t.Fatalf("stream 路由字段不对: %+v", rec.CardAction)
	}
	if !strings.Contains(rec.Text, "[stream_action] retry") {
		t.Fatalf("文本应标注 stream_action: %s", rec.Text)
	}
	if st := f.reload(t); st.RetryRequestedAt == 0 {
		t.Fatal("owner 点击应记录 RetryRequestedAt")
	}

	// Non-owner clicks abandon: recorded as done/ignored, no decision stamped.
	r.processCardAction(nil, cardActionEvent("ou_stranger", "stream_abandon:"+f.stream.ID, "om_card2"))
	recs, _ = f.inbox.ListNew()
	if len(recs) != 1 {
		t.Fatalf("非 owner 点击不应唤醒: %d", len(recs))
	}
	if st := f.reload(t); st.AbandonRequestedAt != 0 {
		t.Fatal("非 owner 点击不应记录决策")
	}

	// Owner clicks abandon: wakes with abandon routing.
	r.processCardAction(nil, cardActionEvent("ou_owner", "stream_abandon:"+f.stream.ID, "om_card3"))
	recs, _ = f.inbox.ListNew()
	if len(recs) != 2 {
		t.Fatalf("owner abandon 应唤醒: %d", len(recs))
	}
	found := false
	for _, rec := range recs {
		if rec.CardAction != nil && rec.CardAction.StreamAction == "abandon" {
			found = true
		}
	}
	if !found {
		t.Fatal("abandon 路由记录缺失")
	}
	if st := f.reload(t); st.AbandonRequestedAt == 0 {
		t.Fatal("owner abandon 应记录时间")
	}
}
