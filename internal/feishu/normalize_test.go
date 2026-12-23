package feishu

import (
	"testing"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/BerBai/feishu-bridge-go/internal/config"
	"github.com/BerBai/feishu-bridge-go/internal/policy"
)

func strptr(s string) *string { return &s }

func normalizeTestClient() *Client {
	cfg := &config.Config{
		Feishu: config.Feishu{AppID: "cli_self_fake"},
		Bridge: config.Bridge{
			AllowOpenIDs: []string{"ou_owner_fake"},
			SelfOpenID:   "ou_self_fake",
			SelfName:     "小满",
			PeerRules: []config.PeerRule{{
				OpenID: "ou_peer_fake", AppID: "cli_peer_fake", ChatID: "oc_group_fake",
				MentionOpenID: "ou_self_fake", MentionName: "小满", Name: "阿澈",
			}},
		},
		Policy: config.Policy{GroupPolicy: "allowlist", AllowBots: "mentions"},
	}
	return &Client{cfg: cfg}
}

// historyBotMessage mirrors what the history API returns for another bot:
// sender identified by app_id only, open_bot_id empty.
func historyBotMessage(senderAppID, chatID string) *larkim.Message {
	return &larkim.Message{
		MessageId: strptr("om_history_fake"),
		ChatId:    strptr(chatID),
		MsgType:   strptr("text"),
		Body:      &larkim.MessageBody{Content: strptr(`{"text":"@_user_1 小满，收到"}`)},
		Sender: &larkim.Sender{
			Id: strptr(senderAppID), IdType: strptr("app_id"), SenderType: strptr("app"),
		},
		Mentions: []*larkim.Mention{{
			Key: strptr("@_user_1"), Id: strptr("ou_self_fake"),
			IdType: strptr("open_id"), Name: strptr("小满"),
		}},
	}
}

func TestNormalizeHistoryPeerBotByAppIDAccepted(t *testing.T) {
	c := normalizeTestClient()
	rec := c.NormalizeHistory(historyBotMessage("cli_peer_fake", "oc_group_fake"), "oc_group_fake", "group")
	if rec.OpenID != "ou_peer_fake" {
		t.Fatalf("OpenID = %q, want peer open_id mapped from app_id", rec.OpenID)
	}
	dec := policy.New(c.cfg, nil, nil).Evaluate(rec)
	if !dec.Accept || dec.Source != "peer_bot" {
		t.Fatalf("backfilled peer message should be accepted: %+v", dec)
	}
}

func TestNormalizeHistoryNonPeerBotStillIgnored(t *testing.T) {
	c := normalizeTestClient()
	rec := c.NormalizeHistory(historyBotMessage("cli_stranger_fake", "oc_group_fake"), "oc_group_fake", "group")
	if rec.OpenID != "cli_stranger_fake" {
		t.Fatalf("OpenID = %q, want unmapped app_id preserved", rec.OpenID)
	}
	dec := policy.New(c.cfg, nil, nil).Evaluate(rec)
	if dec.Accept || dec.Reason != "non-peer bot" {
		t.Fatalf("non-peer bot should stay ignored: %+v", dec)
	}
}

func TestNormalizeHistoryPeerAppIDOtherChatNotMapped(t *testing.T) {
	c := normalizeTestClient()
	rec := c.NormalizeHistory(historyBotMessage("cli_peer_fake", "oc_other_fake"), "oc_other_fake", "group")
	if rec.OpenID != "cli_peer_fake" {
		t.Fatalf("OpenID = %q, want no mapping outside the rule chat", rec.OpenID)
	}
	dec := policy.New(c.cfg, nil, nil).Evaluate(rec)
	if dec.Accept {
		t.Fatalf("peer app_id in another chat must not be accepted: %+v", dec)
	}
}

func TestNormalizeHistoryPeerMentionByAppID(t *testing.T) {
	c := normalizeTestClient()
	item := historyBotMessage("cli_self_fake", "oc_group_fake")
	item.Mentions = []*larkim.Mention{{
		Key: strptr("@_user_1"), Id: strptr("cli_peer_fake"),
		IdType: strptr("app_id"), Name: strptr("阿澈"),
	}}
	rec := c.NormalizeHistory(item, "oc_group_fake", "group")
	if len(rec.Mentions) != 1 || rec.Mentions[0].OpenID != "ou_peer_fake" {
		t.Fatalf("mentions = %+v, want peer mention mapped to open_id", rec.Mentions)
	}
	if rec.OpenID != "ou_self_fake" {
		t.Fatalf("OpenID = %q, want self open_id for own app_id", rec.OpenID)
	}
}

func TestNormalizeEventPeerBotOpenIDUnchanged(t *testing.T) {
	c := normalizeTestClient()
	event := &larkim.P2MessageReceiveV1{Event: &larkim.P2MessageReceiveV1Data{
		Sender: &larkim.EventSender{
			SenderType: strptr("app"),
			SenderId:   &larkim.UserId{OpenId: strptr("ou_peer_fake")},
		},
		Message: &larkim.EventMessage{
			MessageId: strptr("om_event_fake"), ChatId: strptr("oc_group_fake"),
			ChatType: strptr("group"), MessageType: strptr("text"),
			Content: strptr(`{"text":"@_user_1 小满，收到"}`),
			Mentions: []*larkim.MentionEvent{{
				Key: strptr("@_user_1"), Name: strptr("小满"),
				Id: &larkim.UserId{OpenId: strptr("ou_self_fake")},
			}},
		},
	}}
	rec := c.NormalizeEvent(event)
	if rec.OpenID != "ou_peer_fake" {
		t.Fatalf("OpenID = %q, want realtime open_id unchanged", rec.OpenID)
	}
	dec := policy.New(c.cfg, nil, nil).Evaluate(rec)
	if !dec.Accept || dec.Source != "peer_bot" {
		t.Fatalf("realtime peer message should still be accepted: %+v", dec)
	}
}
