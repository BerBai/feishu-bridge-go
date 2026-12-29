package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/dedup"
	"github.com/BerBai/feishu-bridge-go/internal/feishu"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/outbox"
	"github.com/BerBai/feishu-bridge-go/internal/streamstate"
	"github.com/BerBai/feishu-bridge-go/internal/usage"
)

const version = "0.2.5"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	configPath := "config.yaml"
	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--config" {
			if i+1 >= len(args) {
				fmt.Fprintln(os.Stderr, "--config 需要一个路径参数")
				return 2
			}
			configPath = args[i+1]
			i += 2
			continue
		}
		if strings.HasPrefix(arg, "--config=") {
			configPath = strings.TrimPrefix(arg, "--config=")
			i++
			continue
		}
		if arg == "-h" || arg == "--help" || arg == "help" {
			printUsage(os.Stdout)
			return 0
		}
		if strings.HasPrefix(arg, "-") {
			fmt.Fprintf(os.Stderr, "未知全局参数: %s\n", arg)
			printUsage(os.Stderr)
			return 2
		}
		break
	}
	if i >= len(args) {
		printUsage(os.Stderr)
		return 2
	}
	cmd := args[i]
	cmdArgs := args[i+1:]
	switch cmd {
	case "doctor":
		return cmdDoctor(configPath, cmdArgs)
	case "listen":
		return cmdListen(configPath, cmdArgs)
	case "send":
		return cmdSend(configPath, cmdArgs)
	case "send-image":
		return cmdSendImage(configPath, cmdArgs)
	case "send-file":
		return cmdSendFile(configPath, cmdArgs)
	case "send-table":
		return cmdSendTable(configPath, cmdArgs)
	case "send-card":
		return cmdSendCard(configPath, cmdArgs)
	case "send-post":
		return cmdSendPost(configPath, cmdArgs)
	case "enqueue":
		return cmdEnqueue(configPath, cmdArgs)
	case "flush":
		return cmdFlush(configPath, cmdArgs)
	case "react":
		return cmdReact(configPath, cmdArgs)
	case "react-batch":
		return cmdReactBatch(configPath, cmdArgs)
	case "unreact":
		return cmdUnreact(configPath, cmdArgs)
	case "done-silent":
		return cmdDoneSilent(configPath, cmdArgs)
	case "edit":
		return cmdEdit(configPath, cmdArgs)
	case "progress":
		return cmdProgress(configPath, cmdArgs)
	case "heartbeat":
		return cmdHeartbeat(configPath, cmdArgs)
	case "history":
		return cmdHistory(configPath, cmdArgs)
	case "get-message":
		return cmdGetMessage(configPath, cmdArgs)
	case "setup":
		return cmdSetup(configPath, cmdArgs)
	case "doc-read":
		return cmdDocRead(configPath, cmdArgs)
	case "hook-poll":
		return cmdHookPoll(configPath, cmdArgs)
	case "set-reaction":
		return cmdSetReaction(configPath, cmdArgs)
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n", cmd)
		printUsage(os.Stderr)
		return 2
	}
}

func printUsage(w *os.File) {
	fmt.Fprintln(w, "feishu-bridge-go v"+version)
	fmt.Fprintln(w, "用法: bridge [--config config.yaml] <子命令> [参数]")
	fmt.Fprintln(w, "子命令: doctor listen send send-image send-file send-table send-card send-post enqueue flush react react-batch unreact done-silent edit progress heartbeat history get-message doc-read setup hook-poll")
}

type runtime struct {
	cfg     *config.Config
	client  *feishu.Client
	usage   *usage.Tracker
	dedup   *dedup.Index
	inbox   *inbox.Store
	outbox  *outbox.Store
	streams *streamstate.Store
}

func openRuntime(configPath string) (*runtime, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.DataDir(), 0o755); err != nil {
		return nil, err
	}
	tracker, err := usage.Open(cfg.UsagePath())
	if err != nil {
		return nil, err
	}
	dedupIndex, err := dedup.Open(cfg.DedupPath(), cfg.Bridge.InboxPath, time.Duration(cfg.Dedup.WindowHours)*time.Hour)
	if err != nil {
		return nil, err
	}
	streams, err := streamstate.Open(cfg.StreamStatePath())
	if err != nil {
		return nil, err
	}
	return &runtime{
		cfg: cfg, client: feishu.New(cfg, tracker), usage: tracker, dedup: dedupIndex,
		inbox: inbox.New(cfg.Bridge.InboxPath, dedupIndex), outbox: outbox.New(cfg.OutboxPath()), streams: streams,
	}, nil
}

func runtimeOrFail(configPath string) (*runtime, int) {
	rt, err := openRuntime(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置错误: %v\n", err)
		return nil, 1
	}
	return rt, 0
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprintf(os.Stderr, "用法: bridge %s [参数]\n", name) }
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) bool {
	if err := fs.Parse(args); err != nil {
		return false
	}
	return true
}

func addConfigFlag(fs *flag.FlagSet, configPath *string) {
	fs.StringVar(configPath, "config", *configPath, "config.yaml 路径")
}

func visited(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func requireFlags(fs *flag.FlagSet, names ...string) bool {
	for _, name := range names {
		if !visited(fs, name) {
			fmt.Fprintf(os.Stderr, "缺少必填参数 --%s\n", name)
			fs.Usage()
			return false
		}
	}
	return true
}

func firstRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func waitForSent(ctx context.Context, store *outbox.Store, queueID string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	deadline := time.Now().Add(timeout)
	var last *outbox.Record
	for {
		if rec, ok := store.Get(queueID); ok {
			last = rec
			if rec.Status == "sent" && rec.SentMessageID != "" {
				return rec.SentMessageID, nil
			}
		}
		if time.Now().After(deadline) {
			if last != nil {
				return "", fmt.Errorf("发送超时（%s），条目保留在队列中，未标 done，queue_id=%s status=%s attempts=%d last_error=%s", timeout, queueID, last.Status, last.Attempts, feishu.Sanitize(last.LastError))
			}
			return "", fmt.Errorf("发送超时（%s），未找到队列条目 queue_id=%s", timeout, queueID)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
