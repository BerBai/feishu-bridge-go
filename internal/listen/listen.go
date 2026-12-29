package listen

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/dedup"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
	"github.com/BerBai/feishu-bridge-go/internal/filelock"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/outbox"
	"github.com/BerBai/feishu-bridge-go/internal/policy"
	"github.com/BerBai/feishu-bridge-go/internal/streamstate"
)

type Health struct {
	PID         int     `json:"pid"`
	WSState     string  `json:"ws_state"`
	LastFrameAt float64 `json:"last_frame_at"`
	LastEventAt float64 `json:"last_event_at"`
	Reconnects  int     `json:"reconnects"`
	UpdatedAt   float64 `json:"updated_at"`
	// NotConnectedSince 是 WS 离开 connected 状态的起始时刻（unix 秒），connected 时为 0。
	// 看门狗据此判断「进程活着但连接已死」，不能只看 UpdatedAt 新鲜度——
	// healthLoop 每 10 秒无条件刷新 UpdatedAt，连接死了它也新鲜（2026-12-17 71 分钟断线根因）。
	NotConnectedSince float64  `json:"not_connected_since,omitempty"`
	ExitReason        string   `json:"exit_reason,omitempty"`
	BackfillDegraded  []string `json:"backfill_degraded,omitempty"`
	// Version / BuildRevision / StartedAt / BinaryMTime identify the
	// running listen build so doctor and the watchdog can spot version
	// drift (disk binary rebuilt or pulled, running process still old —
	// observed on several bots 2026-12-27, invisible before this).
	Version       string  `json:"version,omitempty"`
	BuildRevision string  `json:"build_revision,omitempty"`
	StartedAt     float64 `json:"started_at,omitempty"`
	BinaryMTime   float64 `json:"binary_mtime,omitempty"`
	// LastBackfillAt is the last completed history backfill (unix
	// seconds), periodic or on reconnect.
	LastBackfillAt float64 `json:"last_backfill_at,omitempty"`
}

// BuildRevision returns the VCS revision stamped into the binary by
// `go build` (empty for builds without VCS info).
func BuildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, kv := range info.Settings {
		if kv.Key == "vcs.revision" {
			rev := kv.Value
			if len(rev) > 12 {
				rev = rev[:12]
			}
			return rev
		}
	}
	return ""
}

// BinaryMTime returns the running executable's mtime (unix seconds).
func BinaryMTime() float64 {
	exe, err := os.Executable()
	if err != nil {
		return 0
	}
	info, err := os.Stat(exe)
	if err != nil {
		return 0
	}
	return float64(info.ModTime().UnixNano()) / 1e9
}

type batchWindow struct {
	id    string
	first time.Time
	last  time.Time
}

type parentResult struct {
	author   string
	resolved bool
}

type Runner struct {
	cfg     *config.Config
	client  *feishu.Client
	inbox   *inbox.Store
	outbox  *outbox.Store
	dedup   *dedup.Index
	policy  *policy.Evaluator
	sender  *Sender
	streams *streamstate.Store
	Logf    func(format string, args ...any)

	mu     sync.Mutex
	health Health
	// wsLastRead 返回 WS 物理连接最近一次入站读时刻（来自 feishu.Client 的
	// 读追踪连接）；nil 表示无追踪（测试或旧接线），帧静默判活跳过。
	wsLastRead func() time.Time
	// notConnectedSince 记录 WS 最近一次离开 connected 的时刻，只在状态迁移时设置，
	// 重复的 reconnecting/disconnected 回调不得重置它——SDK 重连重试会反复触发
	// OnReconnecting，重置计时会让自退永远等不到阈值（2026-12-17 71 分钟断线根因之一）。
	notConnectedSince time.Time
	consecutiveErrs   int
	backfilling       atomic.Bool
	knownChats        map[string]string
	batches           map[string]*batchWindow
	batchSeq          uint64
	parentCache       map[string]parentResult
	targetSelfCache   map[string]bool
	msgLocks          sync.Map
	// Version is the bridge release version, set by main before Run.
	Version string
	// degradedSince tracks when each chat entered backfill-degraded
	// state so periodic backfill can back off (10m) and log throttling
	// instead of spamming the log and API quota every interval.
	degradedSince map[string]time.Time
	// exePath / startBinaryMTime / drift implement listen self-exit on
	// binary drift: after pull+rebuild the running process notices the
	// disk binary is newer and exits so run_listen repulls the new
	// build, without depending on the watchdog cron actually executing
	// (2026-12-29: scheduler checker skipped the watchdog script body
	// while health was connected+fresh, so drift repull never fired).
	exePath          string
	startBinaryMTime float64
	drift            driftTracker
}

// driftTracker requires the newer disk binary to be stable (same mtime
// and size) for a while before acting, so a rebuild/copy still in
// flight does not make listen exit into a half-written binary.
type driftTracker struct {
	candidateMTime float64
	candidateSize  int64
	candidateSince time.Time
}

const (
	// driftMTimeSlack matches the watchdog's >2s drift threshold.
	driftMTimeSlack = 2.0
	// driftStableFor is how long the newer binary must stay unchanged.
	driftStableFor = 10 * time.Second
)

// observe reports whether diskMTime/size is a stable newer binary than
// the one captured at startup.
func (d *driftTracker) observe(diskMTime float64, size int64, startMTime float64, now time.Time) bool {
	if startMTime <= 0 || diskMTime <= startMTime+driftMTimeSlack {
		*d = driftTracker{}
		return false
	}
	if d.candidateMTime != diskMTime || d.candidateSize != size {
		d.candidateMTime = diskMTime
		d.candidateSize = size
		d.candidateSince = now
		return false
	}
	return now.Sub(d.candidateSince) >= driftStableFor
}

func NewRunner(cfg *config.Config, client *feishu.Client, inboxStore *inbox.Store, outboxStore *outbox.Store, dedupIndex *dedup.Index, streams *streamstate.Store) (*Runner, error) {
	streaks, err := policy.OpenStreakStore(cfg.PolicyStatePath())
	if err != nil {
		return nil, err
	}
	exePath, _ := os.Executable()
	startMTime := BinaryMTime()
	r := &Runner{
		cfg: cfg, client: client, inbox: inboxStore, outbox: outboxStore, dedup: dedupIndex, streams: streams,
		Logf: func(string, ...any) {}, knownChats: inboxStore.KnownChatTypes(),
		batches: map[string]*batchWindow{}, parentCache: map[string]parentResult{}, targetSelfCache: map[string]bool{},
		degradedSince:    map[string]time.Time{},
		exePath:          exePath,
		startBinaryMTime: startMTime,
		health:           Health{PID: os.Getpid(), WSState: "starting", BuildRevision: BuildRevision(), StartedAt: nowFloat(), BinaryMTime: startMTime},
	}
	if client != nil {
		r.wsLastRead = client.WSLastReadAt
	}
	r.policy = policy.New(cfg, r.resolveParent, streaks)
	r.sender = NewSender(cfg, client, inboxStore, outboxStore, streams)
	r.sender.Logf = func(format string, args ...any) { r.logf(format, args...) }
	return r, nil
}

func (r *Runner) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

func nowFloat() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func (r *Runner) Run(ctx context.Context) error {
	if err := os.MkdirAll(r.cfg.DataDir(), 0o755); err != nil {
		return err
	}
	lock, err := filelock.Acquire(filepath.Join(r.cfg.DataDir(), "listen.lock"), true, true)
	if err != nil {
		r.logf("另一个 listen 实例正在运行，本实例直接退出（避免双进程重复发信）")
		return nil
	}
	defer lock.Release()
	_, _ = fmt.Fprintf(lock.File(), "%d", os.Getpid())

	// 启动即视为未连接：若 SDK 回调迟迟不来（连 Ready 都没有），自退计时照样走。
	r.mu.Lock()
	r.notConnectedSince = time.Now()
	r.mu.Unlock()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go r.sender.Loop(runCtx)
	go r.healthLoop(runCtx)
	go r.periodicBackfillLoop(runCtx)
	go r.streamWatchLoop(runCtx)
	go r.workerLoop(runCtx)

	events := make(chan any, 512)
	d := dispatcher.NewEventDispatcher("", "")
	d.OnP2MessageReceiveV1(func(_ context.Context, event *larkim.P2MessageReceiveV1) error {
		r.touchEvent()
		rec := r.client.NormalizeEvent(event)
		r.assignBatch(rec)
		select {
		case events <- rec:
		default:
			go func() { events <- rec }()
		}
		return nil
	})
	d.OnP2MessageReactionCreatedV1(func(_ context.Context, event *larkim.P2MessageReactionCreatedV1) error {
		r.touchEvent()
		select {
		case events <- event:
		default:
			go func() { events <- event }()
		}
		return nil
	})
	d.OnP2MessageReactionDeletedV1(func(_ context.Context, event *larkim.P2MessageReactionDeletedV1) error {
		r.touchEvent()
		select {
		case events <- event:
		default:
			go func() { events <- event }()
		}
		return nil
	})
	d.OnP2CardActionTrigger(func(_ context.Context, event *callback.CardActionTriggerEvent) (*callback.CardActionTriggerResponse, error) {
		r.touchEvent()
		select {
		case events <- event:
		default:
			go func() { events <- event }()
		}
		return &callback.CardActionTriggerResponse{Toast: &callback.Toast{Type: "success", Content: "已收到"}}, nil
	})
	go func() {
		for ev := range events {
			r.handleEvent(runCtx, ev)
		}
	}()

	ws := r.client.NewWSClient(d, feishu.WSCallbacks{
		OnReady: func() {
			r.mu.Lock()
			r.health.WSState = "connected"
			r.health.LastFrameAt = nowFloat()
			r.consecutiveErrs = 0
			r.notConnectedSince = time.Time{}
			r.mu.Unlock()
			r.writeHealth()
			r.logf("飞书长连接已连接")
			go r.backfill(runCtx)
		},
		OnError: func(err error) {
			r.mu.Lock()
			r.consecutiveErrs++
			r.health.LastFrameAt = nowFloat()
			if r.health.WSState != "connected" {
				r.markNotConnectedLocked()
			}
			r.mu.Unlock()
			r.logf("飞书长连接错误: %s", feishu.Sanitize(err.Error()))
			r.writeHealth()
		},
		OnReconnecting: func() {
			r.mu.Lock()
			r.health.WSState = "reconnecting"
			r.health.Reconnects++
			r.markNotConnectedLocked()
			r.mu.Unlock()
			// 状态迁移必须打带时间戳的日志：SDK 自己的日志行无时间戳，
			// 2026-12-18 凌晨的误判正源于无法从日志定位断开/重连时刻。
			r.logf("飞书长连接重连中")
			r.writeHealth()
		},
		OnReconnected: func() {
			r.mu.Lock()
			r.health.WSState = "connected"
			r.health.LastFrameAt = nowFloat()
			r.consecutiveErrs = 0
			r.notConnectedSince = time.Time{}
			r.mu.Unlock()
			r.logf("飞书长连接已重连")
			r.writeHealth()
			go r.backfill(runCtx)
		},
		OnDisconnected: func() {
			r.mu.Lock()
			r.health.WSState = "disconnected"
			r.markNotConnectedLocked()
			r.mu.Unlock()
			r.logf("飞书长连接已断开")
			r.writeHealth()
		},
	})

	r.logf("启动飞书长连接监听（Ctrl+C 退出）…")
	startErr := make(chan error, 1)
	go func() { startErr <- ws.Start(runCtx) }()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			ws.Close()
			r.waitStartErr(startErr, "ctx_done")
			return nil
		case err := <-startErr:
			if ctx.Err() != nil {
				return nil
			}
			r.setExitReason("ws_start_returned")
			if err != nil {
				return fmt.Errorf("监听连接结束: %w", err)
			}
			return fmt.Errorf("监听连接结束（非主动退出）")
		case <-ticker.C:
			reason := r.selfExitReason()
			if reason == "" {
				reason = r.binaryDriftReason(time.Now())
			}
			if reason != "" {
				r.setExitReason(reason)
				r.logf("listen 自退: %s", reason)
				ws.Close()
				r.waitStartErr(startErr, "self_exit")
				return fmt.Errorf("listen 自退: %s", reason)
			}
		}
	}
}

// waitStartErr 等 SDK Start 返回，但最多等 15 秒：连接已死时 SDK 的收尾
// 可能迟迟不返回，无界等待会让自退卡死、只能等看门狗下一轮再杀。
// 超时也直接返回让进程退出，run_listen 会在 10 秒后重拉。
func (r *Runner) waitStartErr(startErr <-chan error, why string) {
	if !waitStartErrTimeout(startErr, 15*time.Second) {
		r.logf("等待 WS Start 返回超时（%s），直接退出待重拉", why)
	}
}

func waitStartErrTimeout(startErr <-chan error, timeout time.Duration) bool {
	select {
	case <-startErr:
		return true
	case <-time.After(timeout):
		return false
	}
}

// markNotConnectedLocked 在 WS 离开 connected 时打点；已打点则不重置，
// 避免 SDK 重连重试反复触发回调把自退计时无限推迟。调用方须持有 r.mu。
func (r *Runner) markNotConnectedLocked() {
	if r.notConnectedSince.IsZero() {
		r.notConnectedSince = time.Now()
	}
}

// frameStaleLimit 是「声称 connected 却长时间没有任何入站字节」的自退阈值。
// 服务端 ping 间隔约 120 秒，pong 保证入站字节至少每约 120 秒一次；SDK 自带
// 读超时（2×pingInterval+5s≈245s）是第一道防线，断线回调 + 120 秒非连接
// 自退是第二道。这里是第三道：不依赖 SDK 回调、也不依赖服务端 ping 配置，
// 专防 SDK 读超时失效或 ping 间隔被服务端调得极大时假 connected 长期存活。
// 600 秒可容忍 ping 间隔至约 590 秒，不会误杀正常安静连接。
const frameStaleLimit = 600 * time.Second

func (r *Runner) selfExitReason() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.consecutiveErrs >= 5 {
		return "consecutive_ws_errors>=5"
	}
	if !r.notConnectedSince.IsZero() && time.Since(r.notConnectedSince) > 120*time.Second {
		return "not_connected_over_120s"
	}
	if r.notConnectedSince.IsZero() && r.wsLastRead != nil {
		if last := r.wsLastRead(); !last.IsZero() && time.Since(last) > frameStaleLimit {
			return "no_inbound_frame_over_600s"
		}
	}
	return ""
}

// binaryDriftReason returns a self-exit reason when the executable on
// disk is a stable newer build than the running one. Stat failure
// (binary deleted mid-replace) never exits: there is nothing new to
// repull yet. Only called from the Run ticker goroutine, so the drift
// tracker needs no lock.
func (r *Runner) binaryDriftReason(now time.Time) string {
	if r.exePath == "" || r.startBinaryMTime <= 0 {
		return ""
	}
	info, err := os.Stat(r.exePath)
	if err != nil {
		return ""
	}
	diskMTime := float64(info.ModTime().UnixNano()) / 1e9
	if r.drift.observe(diskMTime, info.Size(), r.startBinaryMTime, now) {
		return fmt.Sprintf("binary_drift disk=%.0f running=%.0f", diskMTime, r.startBinaryMTime)
	}
	return ""
}

func (r *Runner) setExitReason(reason string) {
	r.mu.Lock()
	r.health.ExitReason = reason
	r.health.WSState = "exiting"
	r.mu.Unlock()
	r.writeHealth()
}

func (r *Runner) touchEvent() {
	r.mu.Lock()
	now := nowFloat()
	r.health.LastEventAt = now
	r.health.LastFrameAt = now
	r.mu.Unlock()
}

func (r *Runner) healthLoop(ctx context.Context) {
	r.writeHealth()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.writeHealth()
		}
	}
}

func (r *Runner) writeHealth() {
	r.mu.Lock()
	h := r.health
	h.PID = os.Getpid()
	if h.Version == "" {
		h.Version = r.Version
	}
	h.UpdatedAt = nowFloat()
	// LastFrameAt 取事件触达与物理连接入站读的较新者：pong 流量不触发事件，
	// 只看事件会让安静时段的 last_frame_at 长时间停滞、无法判活。
	if r.wsLastRead != nil {
		if last := r.wsLastRead(); !last.IsZero() {
			if f := float64(last.UnixNano()) / 1e9; f > h.LastFrameAt {
				h.LastFrameAt = f
			}
		}
	}
	if r.notConnectedSince.IsZero() {
		h.NotConnectedSince = 0
	} else {
		h.NotConnectedSince = float64(r.notConnectedSince.UnixNano()) / 1e9
	}
	r.mu.Unlock()
	b, err := json.Marshal(h)
	if err != nil {
		return
	}
	tmp := r.cfg.HealthPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err == nil {
		_ = os.Rename(tmp, r.cfg.HealthPath())
	}
}

func (r *Runner) workerLoop(ctx context.Context) {
	<-ctx.Done()
}

func (r *Runner) handleEvent(ctx context.Context, ev any) {
	switch e := ev.(type) {
	case *inbox.Record:
		r.processMessage(ctx, e)
	case *larkim.P2MessageReactionCreatedV1:
		r.processReaction(ctx, e.Event.MessageId, e.Event.ReactionType, e.Event.OperatorType, e.Event.UserId, e.Event.AppId, e.Event.ActionTime, "added")
	case *larkim.P2MessageReactionDeletedV1:
		r.processReaction(ctx, e.Event.MessageId, e.Event.ReactionType, e.Event.OperatorType, e.Event.UserId, e.Event.AppId, e.Event.ActionTime, "removed")
	case *callback.CardActionTriggerEvent:
		r.processCardAction(ctx, e)
	}
}

func (r *Runner) assignBatch(rec *inbox.Record) {
	if rec == nil || rec.ChatID == "" {
		return
	}
	now := time.Now()
	quiet := time.Duration(r.cfg.Batch.QuietMS) * time.Millisecond
	maxAge := time.Duration(r.cfg.Batch.MaxMS) * time.Millisecond
	r.mu.Lock()
	defer r.mu.Unlock()
	w := r.batches[rec.ChatID]
	if w == nil || now.Sub(w.last) > quiet || now.Sub(w.first) > maxAge {
		r.batchSeq++
		w = &batchWindow{id: fmt.Sprintf("b_%d_%d", now.UnixNano(), r.batchSeq), first: now, last: now}
		r.batches[rec.ChatID] = w
	} else {
		w.last = now
	}
	rec.BatchID = w.id
}

func (r *Runner) resolveParent(parentID string) (string, bool) {
	if parentID == "" {
		return "", false
	}
	r.mu.Lock()
	if cached, ok := r.parentCache[parentID]; ok {
		r.mu.Unlock()
		return cached.author, cached.resolved
	}
	r.mu.Unlock()
	if author, ok := r.inbox.ParentAuthor(parentID); ok {
		r.cacheParent(parentID, author, true)
		return author, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	msg, err := r.client.GetMessage(ctx, parentID)
	if err != nil {
		r.cacheParent(parentID, "", false)
		return "", false
	}
	r.cacheParent(parentID, msg.OpenID, true)
	return msg.OpenID, true
}

func (r *Runner) cacheParent(parentID, author string, resolved bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.parentCache[parentID] = parentResult{author: author, resolved: resolved}
}

// periodicBackfillLoop runs history backfill on a cadence while
// connected. Realtime delivery occasionally drops peer messages even on
// a healthy connection (2026-12-27: a peer's messages only surfaced via
// backfill), so waiting for the next reconnect can lose them for hours.
// Interval from bridge.backfill_interval_seconds (default 60, 0 off).
func (r *Runner) periodicBackfillLoop(ctx context.Context) {
	interval := r.cfg.Bridge.BackfillInterval()
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.mu.Lock()
			connected := r.health.WSState == "connected"
			r.mu.Unlock()
			if connected {
				r.backfill(ctx)
			}
		}
	}
}

func (r *Runner) backfill(ctx context.Context) {
	if !r.backfilling.CompareAndSwap(false, true) {
		return
	}
	defer r.backfilling.Store(false)
	r.mu.Lock()
	chats := make(map[string]string, len(r.knownChats))
	for k, v := range r.knownChats {
		chats[k] = v
	}
	if r.degradedSince == nil {
		r.degradedSince = map[string]time.Time{}
	}
	degradedSince := make(map[string]time.Time, len(r.degradedSince))
	for k, v := range r.degradedSince {
		degradedSince[k] = v
	}
	r.mu.Unlock()
	if len(chats) == 0 {
		return
	}
	ids := make([]string, 0, len(chats))
	for id := range chats {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var degraded []string
	for _, chatID := range ids {
		// A chat missing im:message.group_msg stays degraded until an
		// admin publishes the scope; retrying it every minute only
		// burns API quota and spams the log. Back off to 10 minutes,
		// still often enough to notice the scope being granted.
		if since, ok := degradedSince[chatID]; ok && time.Since(since) < 10*time.Minute {
			degraded = append(degraded, chatID)
			continue
		}
		listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		msgs, err := r.client.ListRecentMessages(listCtx, chatID, chats[chatID], 50)
		cancel()
		if err != nil {
			if feishu.ErrorCode(err) == 230027 {
				degraded = append(degraded, chatID)
				if _, known := degradedSince[chatID]; !known {
					r.logf("历史补拉 %s 降级（缺 im:message.group_msg，需管理员开通发布）: %s", chatID, feishu.Sanitize(err.Error()))
				}
				r.mu.Lock()
				r.degradedSince[chatID] = time.Now()
				r.mu.Unlock()
			} else {
				r.logf("历史补拉 %s 失败，已跳过: %s", chatID, feishu.Sanitize(err.Error()))
			}
			continue
		}
		r.mu.Lock()
		delete(r.degradedSince, chatID)
		r.mu.Unlock()
		added := 0
		for _, msg := range msgs {
			r.assignBatch(msg)
			if r.processMessage(ctx, msg) {
				added++
			}
		}
		if added > 0 {
			r.logf("历史补拉 %s: 找回 %d 条漏收消息", chatID, added)
		}
	}
	r.mu.Lock()
	r.health.BackfillDegraded = degraded
	r.health.LastBackfillAt = nowFloat()
	r.mu.Unlock()
	r.writeHealth()
}

// rescueUnknownPeer resolves an unknown bot sender that @-mentioned
// self in a peer chat via the get-message API, whose sender is the
// stable app_id. A newly added bot registered from mention-perspective
// open_ids can have a different realtime sender open_id, so its real @
// was dropped as "non-peer bot" (阿仁/十一, 2026-12-27) even though
// peer_rules already held its app_id. Returns true when identity was
// resolved to a registered peer and the record updated in place.
func (r *Runner) rescueUnknownPeer(ctx context.Context, rec *inbox.Record) bool {
	if r.client == nil || !policy.IsBotSender(rec.SenderType) {
		return false
	}
	mentionsSelf := false
	for _, m := range rec.Mentions {
		if (r.cfg.Bridge.SelfOpenID != "" && m.OpenID == r.cfg.Bridge.SelfOpenID) ||
			(r.cfg.Bridge.SelfName != "" && m.Name == r.cfg.Bridge.SelfName) {
			mentionsSelf = true
			break
		}
	}
	if !mentionsSelf || !policy.HasPeerRulesForChat(r.cfg, rec.ChatID) {
		return false
	}
	if policy.PeerRuleMatch(r.cfg, rec) != nil {
		return false // already a known peer; nothing to rescue
	}
	fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	fetched, err := r.client.GetMessage(fetchCtx, rec.MessageID)
	cancel()
	if err != nil {
		r.logf("未知 Bot sender 救援回查失败 %s sender=%s: %s", rec.MessageID, rec.OpenID, feishu.Sanitize(err.Error()))
		return false
	}
	if fetched.SenderAppID == "" {
		return false
	}
	rec.SenderAppID = fetched.SenderAppID
	if rule := policy.PeerRuleMatch(r.cfg, rec); rule != nil {
		r.logf("未知 Bot sender 已按 app_id 识别为 peer %s（sender=%s app_id=%s），入箱", rule.Name, rec.OpenID, rec.SenderAppID)
		return true
	}
	return false
}

// markSeen records a message_id in dedup without inboxing it, so
// backfill replays skip it at the Exists check instead of re-running
// policy evaluation (and its circuit-breaker counting) every pass.
func (r *Runner) markSeen(messageID string) {
	if r.dedup == nil || messageID == "" {
		return
	}
	if err := r.dedup.Add(messageID); err != nil {
		r.logf("dedup 记录失败 %s: %s", messageID, err)
	}
}

func (r *Runner) processMessage(ctx context.Context, rec *inbox.Record) bool {
	if rec == nil || rec.OpenID == "" {
		return false
	}
	lockAny, _ := r.msgLocks.LoadOrStore(rec.MessageID, &sync.Mutex{})
	msgLock := lockAny.(*sync.Mutex)
	msgLock.Lock()
	defer msgLock.Unlock()
	if r.inbox.Exists(rec.MessageID) {
		return false
	}
	// Rescue before Evaluate so circuit-breaker streaks count the
	// message once, under its resolved peer identity.
	r.rescueUnknownPeer(ctx, rec)
	dec := r.policy.Evaluate(rec)
	if !dec.Accept {
		r.logf("忽略消息 %s: %s sender=%s sender_type=%s sender_app_id=%s chat=%s mentions_self=%v",
			rec.MessageID, dec.Reason, rec.OpenID, rec.SenderType, rec.SenderAppID, rec.ChatID, dec.Features.MentionsSelf)
		// Record ignored messages in dedup too: otherwise every
		// history-backfill pass re-evaluates them, re-counting the
		// circuit-breaker streak (bot_streak inflated to 276/361,
		// 2026-12-28) and re-logging the same ignore each minute.
		r.markSeen(rec.MessageID)
		return false
	}
	if !feishu.SupportedMsgTypes[rec.MsgType] {
		r.logf("不支持的消息类型，已跳过: %s message_id=%s", rec.MsgType, rec.MessageID)
		r.markSeen(rec.MessageID)
		return false
	}
	rec.Source = dec.Source
	rec.PeerName = dec.PeerName
	features := dec.Features
	rec.Features = &features
	if rec.BatchID == "" {
		r.assignBatch(rec)
	}
	if features.AutoGet {
		getCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		rid, err := r.client.AddReaction(getCtx, rec.MessageID, "Get")
		cancel()
		if err != nil {
			r.logf("Get 表情失败（hook 将兜底） %s: %s", rec.MessageID, feishu.Sanitize(err.Error()))
		} else {
			rec.ReactionID = rid
		}
	}
	switch rec.MsgType {
	case "image", "file", "audio", "media", "video":
		r.saveAttachment(ctx, rec)
	case "interactive":
		r.handleCard(ctx, rec)
	case "post":
		r.downloadPostImages(ctx, rec)
		if rec.Text == "" {
			rec.Text = "[富文本消息]"
		}
	}
	added, err := r.inbox.Append(rec)
	if err != nil {
		r.logf("收件箱写入失败 %s: %s", rec.MessageID, err)
		return false
	}
	if added {
		r.mu.Lock()
		if rec.ChatID != "" && rec.ChatType != "" {
			r.knownChats[rec.ChatID] = rec.ChatType
		}
		r.mu.Unlock()
		text := rec.Text
		if len([]rune(text)) > 40 {
			text = string([]rune(text)[:40])
		}
		r.logf("收件: %s → %s", rec.OpenID, text)
	}
	return added
}

func (r *Runner) storeAttachment(rec *inbox.Record, kind, name string, data []byte) string {
	dir := filepath.Join(r.cfg.DataDir(), "attachments", rec.MessageID)
	_ = os.MkdirAll(dir, 0o755)
	safe := strings.ReplaceAll(filepath.Base(name), "\\", "")
	if safe == "." || safe == "" {
		safe = "attachment.bin"
	}
	dest := filepath.Join(dir, safe)
	ext := filepath.Ext(safe)
	stem := strings.TrimSuffix(safe, ext)
	for n := 2; ; n++ {
		if _, err := os.Stat(dest); os.IsNotExist(err) {
			break
		}
		dest = filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, n, ext))
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return ""
	}
	recordPath := dest
	if rel, err := filepath.Rel(filepath.Dir(r.cfg.Path), dest); err == nil && !strings.HasPrefix(rel, "..") {
		recordPath = filepath.ToSlash(rel)
	}
	rec.Attachments = append(rec.Attachments, inbox.Attachment{Kind: kind, Name: name, Path: recordPath})
	return dest
}

func (r *Runner) saveAttachment(ctx context.Context, rec *inbox.Record) {
	kind := "file"
	label := "附件"
	switch rec.MsgType {
	case "image":
		kind, label = "image", "图片"
	case "audio":
		kind, label = "audio", "语音"
	case "media", "video":
		label = "视频"
	case "file":
		label = "文件"
	}
	key := rec.ImageKey
	if key == "" {
		key = rec.FileKey
	}
	if key == "" {
		rec.Text += fmt.Sprintf("[%s消息，无附件 key]", label)
		return
	}
	var data []byte
	var name string
	var err error
	if kind == "image" {
		data, name, err = r.client.DownloadImage(ctx, key, rec.MessageID)
	} else {
		data, name, err = r.client.DownloadFile(ctx, key, rec.MessageID)
	}
	if err != nil {
		rec.Text += fmt.Sprintf("\n[附件下载失败：%s]", feishu.Sanitize(err.Error()))
		r.logf("附件下载失败 %s: %s", rec.MessageID, feishu.Sanitize(err.Error()))
		return
	}
	dest := r.storeAttachment(rec, kind, name, data)
	rec.FileName = name
	if rec.Text == "" {
		switch kind {
		case "image":
			rec.Text = "[图片]"
		case "audio":
			rec.Text = "[语音]"
		default:
			rec.Text = fmt.Sprintf("[%s：%s]", label, name)
		}
	}
	r.logf("附件已下载: %s (%d 字节)", dest, len(data))
}

// downloadPostImages 下载 post 富文本内嵌图片到 attachments（与独立图片消息
// 同一记录形态）；文本保留 [图片] 占位，成功后附本地路径，失败如实标注原因。
func (r *Runner) downloadPostImages(ctx context.Context, rec *inbox.Record) {
	for _, key := range rec.ImageKeys {
		data, name, err := r.client.DownloadImage(ctx, key, rec.MessageID)
		if err != nil {
			rec.Text += fmt.Sprintf("\n[富文本图片下载失败：%s]", feishu.Sanitize(err.Error()))
			r.logf("富文本图片下载失败 %s: %s", rec.MessageID, feishu.Sanitize(err.Error()))
			continue
		}
		dest := r.storeAttachment(rec, "image", name, data)
		if n := len(rec.Attachments); n > 0 {
			rec.Text += fmt.Sprintf("\n[图片已下载：%s]", rec.Attachments[n-1].Path)
		}
		r.logf("富文本图片已下载: %s (%d 字节)", dest, len(data))
	}
}

func (r *Runner) handleCard(ctx context.Context, rec *inbox.Record) {
	keys := append([]string(nil), rec.ImageKeys...)
	fetched, err := r.client.GetMessage(ctx, rec.MessageID)
	if err != nil {
		note := fmt.Sprintf("[卡片原始内容回查失败：%s]", feishu.Sanitize(err.Error()))
		if rec.Text != "" {
			rec.Text += "\n" + note
		} else {
			rec.Text = note
		}
		r.logf("卡片回查失败 %s: %s", rec.MessageID, feishu.Sanitize(err.Error()))
	} else {
		if fetched.Text != "" {
			rec.Text = fetched.Text
		}
		if len(fetched.ImageKeys) > 0 {
			keys = fetched.ImageKeys
			rec.ImageKeys = keys
		}
		if fetched.RawContent != "" {
			rec.RawContent = fetched.RawContent
		}
	}
	if rec.Text == "" {
		rec.Text = "[卡片消息]"
	}
	for _, key := range keys {
		data, name, err := r.client.DownloadImage(ctx, key, rec.MessageID)
		if err != nil {
			rec.Text += fmt.Sprintf("\n[卡片图片下载失败：%s]", feishu.Sanitize(err.Error()))
			r.logf("卡片图片下载失败 %s: %s", rec.MessageID, feishu.Sanitize(err.Error()))
			continue
		}
		dest := r.storeAttachment(rec, "image", name, data)
		r.logf("卡片图片已下载: %s (%d 字节)", dest, len(data))
	}
}

func (r *Runner) targetIsSelf(ctx context.Context, messageID string) (bool, string) {
	r.mu.Lock()
	if v, ok := r.targetSelfCache[messageID]; ok {
		r.mu.Unlock()
		return v, ""
	}
	r.mu.Unlock()
	msg, err := r.client.GetMessage(ctx, messageID)
	if err != nil {
		return false, ""
	}
	isSelf := msg.OpenID != "" && msg.OpenID == r.cfg.Bridge.SelfOpenID
	r.mu.Lock()
	r.targetSelfCache[messageID] = isSelf
	r.mu.Unlock()
	return isSelf, msg.ChatID
}

func (r *Runner) processReaction(ctx context.Context, messageID *string, reactionType *larkim.Emoji, operatorType *string, userID *larkim.UserId, appID *string, actionTime *string, action string) {
	target := derefStr(messageID)
	if target == "" {
		return
	}
	operator := ""
	if userID != nil {
		operator = derefStr(userID.OpenId)
	}
	if derefStr(operatorType) == "app" || derefStr(appID) == r.cfg.Feishu.AppID || operator == r.cfg.Bridge.SelfOpenID {
		return
	}
	isSelf, chatID := r.targetIsSelf(ctx, target)
	if !isSelf {
		return
	}
	emoji := ""
	if reactionType != nil {
		emoji = derefStr(reactionType.EmojiType)
	}
	synthetic := fmt.Sprintf("reaction:%s:%s:%s:%s:%s", target, operator, emoji, action, derefStr(actionTime))
	if r.inbox.Exists(synthetic) {
		return
	}
	isOwner := r.cfg.IsOwner(operator) || len(r.cfg.Bridge.AllowOpenIDs) == 0
	status := "new"
	ignored := ""
	if !isOwner {
		status = "done"
		ignored = "non-owner reaction"
	}
	if isOwner {
		// Owner reacting counts as attention: reset the bot circuit-breaker
		// counters for this chat, same as the owner speaking (rule 18 dual
		// floor, 2026-12-27).
		r.policy.NoteOwnerReaction(chatID)
	}
	rec := &inbox.Record{
		MessageID: synthetic, ChatID: chatID, ChatType: "group", OpenID: operator,
		MsgType: "reaction", Kind: "reaction", Text: fmt.Sprintf("[reaction] %s on %s", emoji, target),
		Status: status, IgnoredReason: ignored, Source: "owner", SenderType: "user",
		Attachments: []inbox.Attachment{},
		Reaction:    &inbox.Reaction{EmojiType: emoji, OperatorOpenID: operator, TargetMessageID: target, Action: action, Command: r.cfg.Policy.ReactionCommands[emoji]},
	}
	if !isOwner {
		rec.Source = "group_member"
	}
	_, _ = r.inbox.Append(rec)
}

func (r *Runner) processCardAction(ctx context.Context, event *callback.CardActionTriggerEvent) {
	if event == nil || event.Event == nil {
		return
	}
	ev := event.Event
	operator := ""
	if ev.Operator != nil {
		operator = ev.Operator.OpenID
	}
	openMessageID := ""
	chatID := ""
	if ev.Context != nil {
		openMessageID = ev.Context.OpenMessageID
		chatID = ev.Context.OpenChatID
	}
	actionName := ""
	actionTag := ""
	var actionValue map[string]any
	if ev.Action != nil {
		actionName = ev.Action.Name
		actionTag = ev.Action.Tag
		actionValue = ev.Action.Value
	}
	rawAction, _ := json.Marshal(actionValue)
	sum := sha256.Sum256([]byte(openMessageID + "|" + operator + "|" + actionName + "|" + string(rawAction)))
	synthetic := "card:" + hex.EncodeToString(sum[:16])
	if r.inbox.Exists(synthetic) {
		return
	}
	isOwner := r.cfg.IsOwner(operator) || len(r.cfg.Bridge.AllowOpenIDs) == 0
	status := "new"
	ignored := ""
	source := "owner"
	if !isOwner {
		status = "done"
		ignored = "non-owner card action"
		source = "group_member"
	}
	label := actionName
	actionStr := ""
	if v, ok := actionValue["action"]; ok {
		actionStr = fmt.Sprint(v)
	}
	if label == "" {
		label = actionStr
	}
	ca := &inbox.CardAction{ActionValue: actionValue, ActionName: actionName, ActionTag: actionTag, OperatorOpenID: operator, OpenMessageID: openMessageID, Token: ev.Token}
	text := fmt.Sprintf("[card_action] %s", label)
	// Stuck-card buttons: route as a stream decision for the main session.
	// The bridge records the decision but never closes the task itself.
	if action, streamID, ok := classifyStreamAction(actionStr); ok {
		ca.StreamAction = action
		ca.StreamID = streamID
		if st, found := r.streams.Get(streamID); found {
			ca.StreamInboxID = st.InboxMessageID
			ca.StreamChatID = st.ChatID
			text = fmt.Sprintf("[stream_action] %s stream_id=%s inbox_id=%s title=%s", action, streamID, st.InboxMessageID, st.Title)
			if isOwner {
				if err := r.streams.MarkStreamAction(streamID, action); err != nil {
					r.logf("记录 stream 决策失败 %s: %v", streamID, err)
				}
			}
		} else {
			text = fmt.Sprintf("[stream_action] %s stream_id=%s（stream 未找到）", action, streamID)
		}
	}
	rec := &inbox.Record{
		MessageID: synthetic, ChatID: chatID, ChatType: "group", OpenID: operator,
		MsgType: "interactive", Kind: "card_action", Text: text,
		Status: status, IgnoredReason: ignored, Source: source, SenderType: "user",
		Attachments: []inbox.Attachment{},
		CardAction:  ca,
	}
	_, _ = r.inbox.Append(rec)
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
