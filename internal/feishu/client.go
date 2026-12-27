package feishu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	lark "github.com/larksuite/oapi-sdk-go/v3"
	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	larkws "github.com/larksuite/oapi-sdk-go/v3/ws"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/filelock"
	"github.com/BerBai/feishu-bridge-go/internal/usage"
)

const MaxDownloadBytes = 50 * 1024 * 1024
const MaxCardBytes = 28 * 1024

type APIError struct {
	Code       int
	Msg        string
	RetryAfter time.Duration
}

func (e *APIError) Error() string { return fmt.Sprintf("code=%d msg=%s", e.Code, e.Msg) }

func apiError(code int, msg string, header http.Header) error {
	if code == 0 {
		return nil
	}
	e := &APIError{Code: code, Msg: msg}
	if header != nil {
		if v := header.Get("x-ogw-ratelimit-reset"); v != "" {
			if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
				e.RetryAfter = time.Duration(secs) * time.Second
			}
		}
	}
	return e
}

func RetryAfter(err error) time.Duration {
	if e, ok := err.(*APIError); ok {
		return e.RetryAfter
	}
	return 0
}

func ErrorCode(err error) int {
	if e, ok := err.(*APIError); ok {
		return e.Code
	}
	return 0
}

var (
	secretPairRe = regexp.MustCompile(`(?i)(access_key|ticket|app_secret|client_secret|authorization|tenant_access_token|token)=([^&\s]+)`)
	wsURLRe      = regexp.MustCompile(`wss://[^\s?]+\?[^\s]+`)
)

func Sanitize(s string) string {
	s = secretPairRe.ReplaceAllString(s, "$1=REDACTED")
	return wsURLRe.ReplaceAllString(s, "wss://REDACTED")
}

type safeLogger struct{ verbose bool }

func (l safeLogger) Debug(_ context.Context, _ ...interface{}) {}
func (l safeLogger) Info(_ context.Context, args ...interface{}) {
	if l.verbose {
		fmt.Fprintf(os.Stderr, "feishu: %s\n", Sanitize(fmt.Sprint(args...)))
	}
}
func (l safeLogger) Warn(_ context.Context, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "feishu warn: %s\n", Sanitize(fmt.Sprint(args...)))
}
func (l safeLogger) Error(_ context.Context, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "feishu error: %s\n", Sanitize(fmt.Sprint(args...)))
}

type diskTokenCache struct{ path string }

type tokenEntry struct {
	Value     string  `json:"value"`
	ExpiresAt float64 `json:"expires_at"`
}

func (c *diskTokenCache) load() map[string]tokenEntry {
	out := map[string]tokenEntry{}
	raw, err := os.ReadFile(c.path)
	if err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func (c *diskTokenCache) Get(_ context.Context, key string) (string, error) {
	lock, err := filelock.Acquire(c.path, false, false)
	if err != nil {
		return "", err
	}
	defer lock.Release()
	e, ok := c.load()[key]
	if !ok || e.ExpiresAt <= float64(time.Now().UnixNano())/1e9 {
		return "", nil
	}
	return e.Value, nil
}

func (c *diskTokenCache) Set(_ context.Context, key, value string, ttl time.Duration) error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	lock, err := filelock.Acquire(c.path, true, false)
	if err != nil {
		return err
	}
	defer lock.Release()
	data := c.load()
	now := float64(time.Now().UnixNano()) / 1e9
	for k, e := range data {
		if e.ExpiresAt <= now {
			delete(data, k)
		}
	}
	data[key] = tokenEntry{Value: value, ExpiresAt: now + ttl.Seconds()}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	f := lock.File()
	_ = f.Chmod(0o600)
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

type Client struct {
	cfg        *config.Config
	sdk        *lark.Client
	usage      *usage.Tracker
	httpClient *http.Client
	// wsLastReadNano 是 WS 物理连接最近一次读到入站字节的时刻（unix 纳秒）。
	// SDK 的 pong 处理不外露回调，事件又天然稀疏（夜间可数小时无事件），
	// 没有这一信号就无法区分「安静但活着」与「连接已死」——2026-12-18 凌晨
	// 看门狗 worker 正因此把 97 分钟日志静默误判为断线。由 WSDialer 的
	// 读追踪连接在每次成功 Read 时更新，跨重连共享同一计数器。
	wsLastReadNano atomic.Int64
}

// WSLastReadAt 返回 WS 连接最近一次入站读的时刻；从未拨通时为零值。
func (c *Client) WSLastReadAt() time.Time {
	n := c.wsLastReadNano.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// readTrackingConn 包装 WS 底层连接，记录每次成功读到入站字节的时刻。
// 经代理时拨号对象是代理连接，CONNECT 之后的字节即 WS 流量，同样计入。
type readTrackingConn struct {
	net.Conn
	lastRead *atomic.Int64
}

func (c *readTrackingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.lastRead.Store(time.Now().UnixNano())
	}
	return n, err
}

func New(cfg *config.Config, tracker *usage.Tracker) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	hc := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	sdk := lark.NewClient(cfg.Feishu.AppID, cfg.Feishu.AppSecret,
		lark.WithHttpClient(hc),
		lark.WithTokenCache(&diskTokenCache{path: cfg.TokenCachePath()}),
		lark.WithLogger(safeLogger{}),
		lark.WithLogLevel(larkcore.LogLevelWarn),
		lark.WithOpenBaseUrl(cfg.Feishu.Domain),
	)
	return &Client{cfg: cfg, sdk: sdk, usage: tracker, httpClient: hc}
}

func (c *Client) track(kind string) {
	if c.usage != nil {
		c.usage.Add(kind)
	}
}

func strp(s string) *string { return &s }
func boolp(b bool) *bool    { return &b }
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (c *Client) createMessage(ctx context.Context, chatID, msgType, content string) (string, error) {
	c.track("message.create")
	req := larkim.NewCreateMessageReqBuilder().
		ReceiveIdType("chat_id").
		Body(larkim.NewCreateMessageReqBodyBuilder().ReceiveId(chatID).MsgType(msgType).Content(content).Build()).
		Build()
	resp, err := c.sdk.Im.V1.Message.Create(ctx, req)
	if err != nil {
		return "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return "", err
	}
	if resp.Data == nil || resp.Data.MessageId == nil {
		return "", fmt.Errorf("飞书发送失败: 响应无 message_id")
	}
	return *resp.Data.MessageId, nil
}

func (c *Client) SendText(ctx context.Context, chatID, text string) (string, error) {
	b, _ := json.Marshal(map[string]string{"text": text})
	return c.createMessage(ctx, chatID, "text", string(b))
}

func (c *Client) ReplyMessage(ctx context.Context, messageID, msgType, content string) (string, error) {
	c.track("message.reply")
	req := larkim.NewReplyMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewReplyMessageReqBodyBuilder().MsgType(msgType).Content(content).ReplyInThread(false).Build()).
		Build()
	resp, err := c.sdk.Im.V1.Message.Reply(ctx, req)
	if err != nil {
		return "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return "", err
	}
	if resp.Data == nil || resp.Data.MessageId == nil {
		return "", fmt.Errorf("飞书引用回复失败: 响应无 message_id")
	}
	return *resp.Data.MessageId, nil
}

func (c *Client) ReplyText(ctx context.Context, messageID, text string) (string, error) {
	b, _ := json.Marshal(map[string]string{"text": text})
	return c.ReplyMessage(ctx, messageID, "text", string(b))
}

func marshalCard(card map[string]any) (string, error) {
	b, err := json.Marshal(card)
	if err != nil {
		return "", err
	}
	if len(b) > MaxCardBytes {
		return "", fmt.Errorf("卡片超过 %dKB 本地上限（%d bytes），请拆分内容", MaxCardBytes/1024, len(b))
	}
	return string(b), nil
}

func (c *Client) SendCard(ctx context.Context, chatID string, card map[string]any) (string, error) {
	content, err := marshalCard(card)
	if err != nil {
		return "", err
	}
	return c.createMessage(ctx, chatID, "interactive", content)
}

func (c *Client) ReplyCard(ctx context.Context, messageID string, card map[string]any) (string, error) {
	content, err := marshalCard(card)
	if err != nil {
		return "", err
	}
	return c.ReplyMessage(ctx, messageID, "interactive", content)
}

func marshalPost(post map[string]any) (string, error) {
	b, err := json.Marshal(post)
	if err != nil {
		return "", err
	}
	if len(b) > MaxCardBytes {
		return "", fmt.Errorf("post 超过 %dKB 本地上限（%d bytes），请拆分内容", MaxCardBytes/1024, len(b))
	}
	return string(b), nil
}

func (c *Client) SendPost(ctx context.Context, chatID string, post map[string]any) (string, error) {
	content, err := marshalPost(post)
	if err != nil {
		return "", err
	}
	return c.createMessage(ctx, chatID, "post", content)
}

func (c *Client) ReplyPost(ctx context.Context, messageID string, post map[string]any) (string, error) {
	content, err := marshalPost(post)
	if err != nil {
		return "", err
	}
	return c.ReplyMessage(ctx, messageID, "post", content)
}

func (c *Client) EditText(ctx context.Context, messageID, text string) (string, error) {
	c.track("message.update")
	b, _ := json.Marshal(map[string]string{"text": text})
	req := larkim.NewUpdateMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewUpdateMessageReqBodyBuilder().MsgType("text").Content(string(b)).Build()).
		Build()
	resp, err := c.sdk.Im.V1.Message.Update(ctx, req)
	if err != nil {
		return "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return "", err
	}
	return messageID, nil
}

func (c *Client) EditCard(ctx context.Context, messageID string, card map[string]any) (string, error) {
	c.track("message.patch")
	content, err := marshalCard(card)
	if err != nil {
		return "", err
	}
	req := larkim.NewPatchMessageReqBuilder().
		MessageId(messageID).
		Body(larkim.NewPatchMessageReqBodyBuilder().Content(content).Build()).
		Build()
	resp, err := c.sdk.Im.V1.Message.Patch(ctx, req)
	if err != nil {
		return "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return "", err
	}
	return messageID, nil
}

func (c *Client) AddReaction(ctx context.Context, messageID, emoji string) (string, error) {
	c.track("reaction.create")
	req := larkim.NewCreateMessageReactionReqBuilder().
		MessageId(messageID).
		Body(larkim.NewCreateMessageReactionReqBodyBuilder().ReactionType(larkim.NewEmojiBuilder().EmojiType(emoji).Build()).Build()).
		Build()
	resp, err := c.sdk.Im.V1.MessageReaction.Create(ctx, req)
	if err != nil {
		return "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return "", err
	}
	if resp.Data == nil || resp.Data.ReactionId == nil {
		return "", fmt.Errorf("加表情失败: 响应无 reaction_id")
	}
	return *resp.Data.ReactionId, nil
}

func (c *Client) RemoveReaction(ctx context.Context, messageID, reactionID string) error {
	c.track("reaction.delete")
	req := larkim.NewDeleteMessageReactionReqBuilder().MessageId(messageID).ReactionId(reactionID).Build()
	resp, err := c.sdk.Im.V1.MessageReaction.Delete(ctx, req)
	if err != nil {
		return err
	}
	return apiError(resp.Code, resp.Msg, resp.Header)
}

func (c *Client) UploadImage(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	c.track("image.create")
	req := larkim.NewCreateImageReqBuilder().
		Body(larkim.NewCreateImageReqBodyBuilder().ImageType("message").Image(f).Build()).
		Build()
	resp, err := c.sdk.Im.V1.Image.Create(ctx, req)
	if err != nil {
		return "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return "", err
	}
	if resp.Data == nil || resp.Data.ImageKey == nil {
		return "", fmt.Errorf("飞书上传图片失败: 响应无 image_key")
	}
	return *resp.Data.ImageKey, nil
}

func (c *Client) ReplyImage(ctx context.Context, messageID, path string) (string, error) {
	key, err := c.UploadImage(ctx, path)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(map[string]string{"image_key": key})
	return c.ReplyMessage(ctx, messageID, "image", string(b))
}

func (c *Client) SendImage(ctx context.Context, chatID, path string) (string, error) {
	key, err := c.UploadImage(ctx, path)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(map[string]string{"image_key": key})
	return c.createMessage(ctx, chatID, "image", string(b))
}

// feishuFileType maps a local file extension to the file_type enum of
// POST /im/v1/files. Anything without a dedicated type (zip/tar/json/...)
// goes as "stream", which Feishu delivers as a plain downloadable file.
func feishuFileType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".pdf":
		return "pdf"
	case ".doc", ".docx":
		return "doc"
	case ".xls", ".xlsx":
		return "xls"
	case ".ppt", ".pptx":
		return "ppt"
	case ".mp4":
		return "mp4"
	case ".opus":
		return "opus"
	default:
		return "stream"
	}
}

const MaxUploadFileBytes = 30 * 1024 * 1024

func (c *Client) UploadFile(ctx context.Context, path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Size() == 0 {
		return "", fmt.Errorf("飞书上传文件失败: 文件为空 (%s)", filepath.Base(path))
	}
	if info.Size() > MaxUploadFileBytes {
		return "", fmt.Errorf("飞书上传文件失败: 文件超过 30MB 上限 (%s, %d bytes)", filepath.Base(path), info.Size())
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	c.track("file.create")
	req := larkim.NewCreateFileReqBuilder().
		Body(larkim.NewCreateFileReqBodyBuilder().
			FileType(feishuFileType(path)).
			FileName(filepath.Base(path)).
			File(f).
			Build()).
		Build()
	resp, err := c.sdk.Im.V1.File.Create(ctx, req)
	if err != nil {
		return "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return "", err
	}
	if resp.Data == nil || resp.Data.FileKey == nil {
		return "", fmt.Errorf("飞书上传文件失败: 响应无 file_key")
	}
	return *resp.Data.FileKey, nil
}

func (c *Client) ReplyFile(ctx context.Context, messageID, path string) (string, error) {
	key, err := c.UploadFile(ctx, path)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(map[string]string{"file_key": key})
	return c.ReplyMessage(ctx, messageID, "file", string(b))
}

func (c *Client) SendFile(ctx context.Context, chatID, path string) (string, error) {
	key, err := c.UploadFile(ctx, path)
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(map[string]string{"file_key": key})
	return c.createMessage(ctx, chatID, "file", string(b))
}

func readLimited(r io.Reader, kind, key string) ([]byte, error) {
	if r == nil {
		return nil, fmt.Errorf("下载%s失败: 响应无文件内容 (key=%s)", kind, key)
	}
	b, err := io.ReadAll(io.LimitReader(r, MaxDownloadBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxDownloadBytes {
		return nil, fmt.Errorf("下载%s失败: 文件超过 %dMB 上限 (key=%s)", kind, MaxDownloadBytes/1024/1024, key)
	}
	return b, nil
}

func (c *Client) DownloadMessageResource(ctx context.Context, messageID, key, resourceType string) ([]byte, string, error) {
	c.track("message_resource.get")
	req := larkim.NewGetMessageResourceReqBuilder().MessageId(messageID).FileKey(key).Type(resourceType).Build()
	resp, err := c.sdk.Im.V1.MessageResource.Get(ctx, req)
	if err != nil {
		return nil, "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return nil, "", err
	}
	kind := "文件"
	if resourceType == "image" {
		kind = "图片"
	}
	b, err := readLimited(resp.File, kind, key)
	if err != nil {
		return nil, "", err
	}
	name := resp.FileName
	if name == "" {
		name = key + ".bin"
	}
	return b, name, nil
}

func (c *Client) DownloadImage(ctx context.Context, imageKey, messageID string) ([]byte, string, error) {
	if messageID != "" {
		if b, name, err := c.DownloadMessageResource(ctx, messageID, imageKey, "image"); err == nil {
			return b, name, nil
		}
	}
	c.track("image.get")
	req := larkim.NewGetImageReqBuilder().ImageKey(imageKey).Build()
	resp, err := c.sdk.Im.V1.Image.Get(ctx, req)
	if err != nil {
		return nil, "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return nil, "", err
	}
	b, err := readLimited(resp.File, "图片", imageKey)
	if err != nil {
		return nil, "", err
	}
	name := resp.FileName
	if name == "" {
		name = imageKey + ".bin"
	}
	return b, name, nil
}

func (c *Client) DownloadFile(ctx context.Context, fileKey, messageID string) ([]byte, string, error) {
	if messageID != "" {
		if b, name, err := c.DownloadMessageResource(ctx, messageID, fileKey, "file"); err == nil {
			return b, name, nil
		}
	}
	c.track("file.get")
	req := larkim.NewGetFileReqBuilder().FileKey(fileKey).Build()
	resp, err := c.sdk.Im.V1.File.Get(ctx, req)
	if err != nil {
		return nil, "", err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return nil, "", err
	}
	b, err := readLimited(resp.File, "文件", fileKey)
	if err != nil {
		return nil, "", err
	}
	name := resp.FileName
	if name == "" {
		name = fileKey + ".bin"
	}
	return b, name, nil
}

func (c *Client) GetMessage(ctx context.Context, messageID string) (*NormalizedMessage, error) {
	c.track("message.get")
	req := larkim.NewGetMessageReqBuilder().MessageId(messageID).CardMsgContentType("raw_card_content").Build()
	resp, err := c.sdk.Im.V1.Message.Get(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return nil, err
	}
	if resp.Data == nil || len(resp.Data.Items) == 0 {
		return nil, fmt.Errorf("获取单条消息失败: 消息不存在 (message_id=%s)", messageID)
	}
	return c.normalizeHistory(resp.Data.Items[0], ""), nil
}

func (c *Client) ListRecentMessages(ctx context.Context, chatID, chatType string, pageSize int) ([]*NormalizedMessage, error) {
	if pageSize <= 0 {
		pageSize = 50
	}
	c.track("message.list")
	req := larkim.NewListMessageReqBuilder().
		ContainerIdType("chat").ContainerId(chatID).SortType("ByCreateTimeDesc").PageSize(pageSize).
		CardMsgContentType("raw_card_content").Build()
	resp, err := c.sdk.Im.V1.Message.List(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := apiError(resp.Code, resp.Msg, resp.Header); err != nil {
		return nil, err
	}
	var out []*NormalizedMessage
	if resp.Data != nil {
		for i := len(resp.Data.Items) - 1; i >= 0; i-- {
			out = append(out, c.NormalizeHistory(resp.Data.Items[i], chatID, chatType))
		}
	}
	return out, nil
}

type WSCallbacks struct {
	OnReady        func()
	OnError        func(error)
	OnReconnecting func()
	OnReconnected  func()
	OnDisconnected func()
}

// NewWSClient builds the long-connection client with explicit proxy-aware
// HTTP and WebSocket dialers. Spike-1 verified both SDK defaults and this
// explicit configuration connect through the VM egress proxy.
func (c *Client) NewWSClient(d *dispatcher.EventDispatcher, callbacks WSCallbacks) *larkws.Client {
	opts := []larkws.ClientOption{
		larkws.WithEventHandler(d),
		larkws.WithLogger(safeLogger{verbose: true}),
		larkws.WithLogLevel(larkcore.LogLevelInfo),
		larkws.WithHttpClient(c.httpClient),
		larkws.WithWebSocketDialer(c.WSDialer()),
		larkws.WithAutoReconnect(true),
		larkws.WithDomain(c.cfg.Feishu.Domain),
	}
	if callbacks.OnReady != nil {
		opts = append(opts, larkws.WithOnReady(callbacks.OnReady))
	}
	if callbacks.OnError != nil {
		opts = append(opts, larkws.WithOnError(callbacks.OnError))
	}
	if callbacks.OnReconnecting != nil {
		opts = append(opts, larkws.WithOnReconnecting(callbacks.OnReconnecting))
	}
	if callbacks.OnReconnected != nil {
		opts = append(opts, larkws.WithOnReconnected(callbacks.OnReconnected))
	}
	if callbacks.OnDisconnected != nil {
		opts = append(opts, larkws.WithOnDisconnected(callbacks.OnDisconnected))
	}
	return larkws.NewClient(c.cfg.Feishu.AppID, c.cfg.Feishu.AppSecret, opts...)
}

func (c *Client) WSDialer() *websocket.Dialer {
	d := *websocket.DefaultDialer
	d.Proxy = http.ProxyFromEnvironment
	d.HandshakeTimeout = 15 * time.Second
	// 自定义拨号以便给每条物理连接套上读追踪：SDK 的读超时（pongWait）
	// 是第一道防线，这里的入站字节时刻是 listen 自退与看门狗的独立判据，
	// 不依赖 SDK 回调是否触发。拨通即打点，避免握手期被判无帧。
	d.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		nd := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 15 * time.Second}
		conn, err := nd.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		c.wsLastReadNano.Store(time.Now().UnixNano())
		return &readTrackingConn{Conn: conn, lastRead: &c.wsLastReadNano}, nil
	}
	return &d
}

type BotInfo struct {
	OpenID         string
	Name           string
	ActivateStatus int
}

func (c *Client) BotInfo(ctx context.Context) (*BotInfo, error) {
	c.track("bot.info")
	resp, err := c.sdk.Get(ctx, "/open-apis/bot/v3/info", nil, larkcore.AccessTokenTypeTenant)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("bot/v3/info 响应为空")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("bot/v3/info HTTP %d", resp.StatusCode)
	}
	var result struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Bot  struct {
			OpenID         string `json:"open_id"`
			AppName        string `json:"app_name"`
			ActivateStatus int    `json:"activate_status"`
		} `json:"bot"`
	}
	if err := json.Unmarshal(resp.RawBody, &result); err != nil {
		return nil, fmt.Errorf("bot/v3/info 解析失败: %w", err)
	}
	if result.Code != 0 {
		return nil, apiError(result.Code, result.Msg, resp.Header)
	}
	return &BotInfo{OpenID: result.Bot.OpenID, Name: result.Bot.AppName, ActivateStatus: result.Bot.ActivateStatus}, nil
}

func (c *Client) HTTPClient() *http.Client { return c.httpClient }
func (c *Client) SDK() *lark.Client        { return c.sdk }
func (c *Client) Config() *config.Config   { return c.cfg }

var _ = strings.TrimSpace
var _ = strp
var _ = boolp
