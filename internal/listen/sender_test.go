package listen

import (
	"path/filepath"
	"testing"

	"github.com/BerBai/feishu-bridge-go/internal/inbox"
	"github.com/BerBai/feishu-bridge-go/internal/outbox"
)

func newSenderForTest(t *testing.T) (*Sender, *inbox.Store) {
	t.Helper()
	ib := inbox.New(filepath.Join(t.TempDir(), "inbox.jsonl"), nil)
	return &Sender{inbox: ib}, ib
}

func TestReplyTargetRealMessageID(t *testing.T) {
	s, _ := newSenderForTest(t)
	if got := s.replyTarget(&outbox.Record{Kind: "reply", ReplyTo: "om_real1", InboxMessageID: "om_real1"}); got != "om_real1" {
		t.Errorf("replyTarget = %q, want om_real1", got)
	}
	if got := s.replyTarget(&outbox.Record{Kind: "stream_open", InboxMessageID: "om_real2"}); got != "om_real2" {
		t.Errorf("replyTarget = %q, want om_real2", got)
	}
	if got := s.replyTarget(&outbox.Record{Kind: "progress", InboxMessageID: "om_real3"}); got != "" {
		t.Errorf("replyTarget = %q, want empty for progress", got)
	}
}

// Regression (2026-12-17): replies to card_action records quoted the
// synthetic "card:<hash>" inbox id, Feishu rejected it with 99992354 and
// the sender downgraded only after a wasted API call. The reply must quote
// the clicked card's real message id instead.
func TestReplyTargetCardActionQuotesClickedCard(t *testing.T) {
	s, ib := newSenderForTest(t)
	if _, err := ib.Append(&inbox.Record{
		MessageID: "card:abc123", ChatID: "oc_p2p", Kind: "card_action",
		CardAction: &inbox.CardAction{OpenMessageID: "om_clicked_card"},
	}); err != nil {
		t.Fatal(err)
	}
	got := s.replyTarget(&outbox.Record{Kind: "reply", ReplyTo: "card:abc123", InboxMessageID: "card:abc123"})
	if got != "om_clicked_card" {
		t.Errorf("replyTarget = %q, want om_clicked_card", got)
	}
}

func TestReplyTargetReactionQuotesTargetMessage(t *testing.T) {
	s, ib := newSenderForTest(t)
	if _, err := ib.Append(&inbox.Record{
		MessageID: "reaction:om_target:ou_owner:OK:confirm:1", ChatID: "oc_p2p", Kind: "reaction",
		Reaction: &inbox.Reaction{TargetMessageID: "om_target"},
	}); err != nil {
		t.Fatal(err)
	}
	got := s.replyTarget(&outbox.Record{Kind: "reply", ReplyTo: "reaction:om_target:ou_owner:OK:confirm:1", InboxMessageID: "reaction:om_target:ou_owner:OK:confirm:1"})
	if got != "om_target" {
		t.Errorf("replyTarget = %q, want om_target", got)
	}
}

func TestReplyTargetSyntheticWithoutRealMessageSendsPlain(t *testing.T) {
	s, ib := newSenderForTest(t)
	if _, err := ib.Append(&inbox.Record{
		MessageID: "card:no_open_id", ChatID: "oc_p2p", Kind: "card_action",
		CardAction: &inbox.CardAction{},
	}); err != nil {
		t.Fatal(err)
	}
	if got := s.replyTarget(&outbox.Record{Kind: "reply", ReplyTo: "card:no_open_id", InboxMessageID: "card:no_open_id"}); got != "" {
		t.Errorf("replyTarget = %q, want empty (plain send, no doomed quote attempt)", got)
	}
	if got := s.replyTarget(&outbox.Record{Kind: "reply", ReplyTo: "card:missing", InboxMessageID: "card:missing"}); got != "" {
		t.Errorf("replyTarget = %q, want empty for unknown synthetic id", got)
	}
}
