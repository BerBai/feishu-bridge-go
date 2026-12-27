package feishu

import (
	"strings"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/BerBai/feishu-bridge-go/internal/inbox"
)

type NormalizedMessage = inbox.Record

var SupportedMsgTypes = map[string]bool{
	"text": true, "post": true, "image": true, "file": true,
	"audio": true, "media": true, "video": true,
	"merge_forward": true, "merged_forward": true, "interactive": true,
}

func normalizeSenderType(v string) string {
	if v == "bot" {
		return "app"
	}
	return v
}

func (c *Client) NormalizeEvent(event *larkim.P2MessageReceiveV1) *NormalizedMessage {
	if event == nil || event.Event == nil || event.Event.Message == nil {
		return &NormalizedMessage{Attachments: []inbox.Attachment{}}
	}
	msg := event.Event.Message
	msgType := deref(msg.MessageType)
	raw := deref(msg.Content)
	if raw == "" {
		raw = "{}"
	}
	extracted := ExtractContent(msgType, raw)
	rec := &NormalizedMessage{
		MessageID: deref(msg.MessageId), ChatID: deref(msg.ChatId), ChatType: deref(msg.ChatType),
		MsgType: msgType, Text: extracted.Text, ImageKey: extracted.ImageKey,
		FileKey: extracted.FileKey, FileName: extracted.FileName, ImageKeys: extracted.ImageKeys,
		ParentID: deref(msg.ParentId), Attachments: []inbox.Attachment{}, Kind: "message",
	}
	if event.Event.Sender != nil {
		rec.SenderType = normalizeSenderType(deref(event.Event.Sender.SenderType))
		if sid := event.Event.Sender.SenderId; sid != nil {
			rec.OpenID = deref(sid.OpenId)
			// Bot senders may arrive with an app_id (cli_...) in one of
			// the id slots, or with open_id empty. Capture whatever
			// stable identifier is present so peer matching and ignore
			// logs have something to work with instead of a blank.
			for _, cand := range []string{deref(sid.OpenId), deref(sid.UserId), deref(sid.UnionId)} {
				if strings.HasPrefix(cand, "cli_") {
					rec.SenderAppID = cand
					break
				}
			}
			if rec.OpenID == "" {
				rec.OpenID = deref(sid.UserId)
			}
			if rec.OpenID == "" {
				rec.OpenID = deref(sid.UnionId)
			}
			if rec.SenderAppID != "" {
				if openID := c.peerOpenIDByAppID(rec.SenderAppID, rec.ChatID); openID != "" {
					rec.OpenID = openID
				}
			}
		}
	}
	for _, m := range msg.Mentions {
		if m == nil {
			continue
		}
		mention := inbox.Mention{Key: deref(m.Key), Name: deref(m.Name)}
		if m.Id != nil {
			mention.OpenID = deref(m.Id.OpenId)
		}
		rec.Mentions = append(rec.Mentions, mention)
	}
	if msgType == "merge_forward" || msgType == "merged_forward" || msgType == "interactive" {
		rec.RawContent = raw
	}
	return rec
}

// peerOpenIDByAppID maps a peer bot's app_id back to the open_id registered
// in peer_rules for this chat. The history API identifies other bots by
// app_id only (open_bot_id comes back empty), so backfilled peer messages
// would otherwise never match the open_id-based peer rules.
func (c *Client) peerOpenIDByAppID(appID, chatID string) string {
	if appID == "" {
		return ""
	}
	for _, rule := range c.cfg.Bridge.PeerRules {
		if rule.AppID == appID && rule.ChatID == chatID {
			return rule.OpenID
		}
	}
	return ""
}

func (c *Client) senderOpenID(sender *larkim.Sender, chatID string) string {
	if sender == nil {
		return ""
	}
	if id := deref(sender.OpenBotId); id != "" {
		return id
	}
	id := deref(sender.Id)
	idType := deref(sender.IdType)
	if idType == "open_id" || idType == "" {
		return id
	}
	if idType == "app_id" || normalizeSenderType(deref(sender.SenderType)) == "app" {
		if id == c.cfg.Feishu.AppID {
			return c.cfg.Bridge.SelfOpenID
		}
		if openID := c.peerOpenIDByAppID(id, chatID); openID != "" {
			return openID
		}
	}
	return id
}

func (c *Client) normalizeHistory(item *larkim.Message, chatID string) *NormalizedMessage {
	return c.NormalizeHistory(item, chatID, "")
}

func (c *Client) NormalizeHistory(item *larkim.Message, chatID, chatType string) *NormalizedMessage {
	if item == nil {
		return &NormalizedMessage{Attachments: []inbox.Attachment{}}
	}
	msgType := deref(item.MsgType)
	raw := "{}"
	if item.Body != nil && deref(item.Body.Content) != "" {
		raw = deref(item.Body.Content)
	}
	extracted := ExtractContent(msgType, raw)
	rec := &NormalizedMessage{
		MessageID: deref(item.MessageId), ChatID: deref(item.ChatId), ChatType: chatType,
		MsgType: msgType, Text: extracted.Text, ImageKey: extracted.ImageKey,
		FileKey: extracted.FileKey, FileName: extracted.FileName, ImageKeys: extracted.ImageKeys,
		ParentID: deref(item.ParentId), Attachments: []inbox.Attachment{}, Kind: "message",
	}
	if rec.ChatID == "" {
		rec.ChatID = chatID
	}
	rec.CreateTime = deref(item.CreateTime)
	if item.Sender != nil {
		rec.OpenID = c.senderOpenID(item.Sender, rec.ChatID)
		rec.SenderType = normalizeSenderType(deref(item.Sender.SenderType))
		if deref(item.Sender.IdType) == "app_id" || strings.HasPrefix(deref(item.Sender.Id), "cli_") {
			rec.SenderAppID = deref(item.Sender.Id)
		}
	}
	for _, m := range item.Mentions {
		if m == nil {
			continue
		}
		mention := inbox.Mention{Key: deref(m.Key), Name: deref(m.Name)}
		id := deref(m.Id)
		idType := deref(m.IdType)
		if idType == "open_id" || idType == "" {
			mention.OpenID = id
		} else if idType == "app_id" && id == c.cfg.Feishu.AppID {
			mention.OpenID = c.cfg.Bridge.SelfOpenID
		} else if idType == "app_id" {
			mention.OpenID = c.peerOpenIDByAppID(id, rec.ChatID)
		}
		rec.Mentions = append(rec.Mentions, mention)
	}
	if msgType == "merge_forward" || msgType == "merged_forward" || msgType == "interactive" {
		rec.RawContent = raw
	}
	return rec
}
