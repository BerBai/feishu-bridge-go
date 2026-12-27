package main

import (
	"testing"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/inbox"
)

func TestSelectWakeRecordsBatchMaturityAndCircuit(t *testing.T) {
	cfg := &config.Config{Batch: config.Batch{QuietMS: 3000, MaxMS: 10000}}
	now := int64(1000)
	records := []*inbox.Record{
		{MessageID: "m1", Kind: "message", BatchID: "b1", ReceivedAt: 990},
		{MessageID: "m2", Kind: "message", BatchID: "b1", ReceivedAt: 996, Features: &inbox.Features{CircuitBreaker: true, CircuitLoop: true}},
		{MessageID: "m3", Kind: "message", BatchID: "b2", ReceivedAt: 999},
		{MessageID: "card1", Kind: "card_action", ReceivedAt: 999},
	}
	toWake, batchIDs, circuit, circuitLoop, immature := selectWakeRecords(cfg, records, map[string]int64{}, now, 600)
	if len(toWake) != 3 || toWake[0].MessageID != "m1" || toWake[1].MessageID != "m2" || toWake[2].MessageID != "card1" {
		t.Fatalf("toWake = %+v", toWake)
	}
	if len(batchIDs) != 1 || batchIDs[0] != "b1" || !circuit || !circuitLoop || !immature {
		t.Fatalf("batchIDs=%v circuit=%v circuitLoop=%v immature=%v", batchIDs, circuit, circuitLoop, immature)
	}
}

func TestSelectWakeRecordsSeenCooldown(t *testing.T) {
	cfg := &config.Config{Batch: config.Batch{QuietMS: 3000, MaxMS: 10000}}
	records := []*inbox.Record{{MessageID: "m1", Kind: "message", ReceivedAt: 900}}
	toWake, _, _, _, _ := selectWakeRecords(cfg, records, map[string]int64{"m1": 990}, 1000, 600)
	if len(toWake) != 0 {
		t.Fatalf("recent seen should not wake: %+v", toWake)
	}
	toWake, _, _, _, _ = selectWakeRecords(cfg, records, map[string]int64{"m1": 300}, 1000, 600)
	if len(toWake) != 1 {
		t.Fatalf("stale seen should wake: %+v", toWake)
	}
}
