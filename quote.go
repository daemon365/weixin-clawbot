package weixin

import (
	"crypto/md5"
	"fmt"
	"strings"
)

// ResolvePartialQuote extracts the user's selection from the original message.
// It returns false when the delimiters or the optional protocol checksum disagree.
func ResolvePartialQuote(text string, partial PartialText) (string, bool) {
	start := occurrence(text, partial.Start, partial.StartIndex, 0)
	if start < 0 {
		return "", false
	}
	// Weixin clients count the end marker either from the beginning of
	// the message or from the end of the start marker.
	for _, from := range []int{0, start + len(partial.Start)} {
		end := occurrence(text, partial.End, partial.EndIndex, from)
		if end < start {
			continue
		}
		selected := text[start : end+len(partial.End)]
		if partial.QuoteMD5 == "" || strings.EqualFold(partial.QuoteMD5, fmt.Sprintf("%x", md5.Sum([]byte(selected)))) {
			return selected, true
		}
	}
	return "", false
}

func occurrence(text, marker string, index, offset int) int {
	if marker == "" || index < 0 {
		return -1
	}
	for {
		i := strings.Index(text[offset:], marker)
		if i < 0 {
			return -1
		}
		if index == 0 {
			return offset + i
		}
		offset += i + len(marker)
		index--
	}
}

// Keep the current message separate from the quoted content in MessageContext.
// BodyFromItemList continues to provide the combined text for existing callers.
func messageBody(items []MessageItem) string {
	for _, item := range items {
		switch item.Type {
		case MessageItemTypeText:
			if item.TextItem != nil {
				return item.TextItem.Text
			}
		case MessageItemTypeImage:
			return "[图片]"
		case MessageItemTypeVideo:
			return "[视频]"
		case MessageItemTypeFile:
			return "[文件]"
		case MessageItemTypeVoice:
			if item.VoiceItem != nil && item.VoiceItem.Text != "" {
				return item.VoiceItem.Text
			}
			return "[语音]"
		}
	}
	return ""
}

func (ctx *MessageContext) applyQuote(items []MessageItem) {
	for _, item := range items {
		ref := item.RefMessage
		if ref == nil {
			continue
		}
		ctx.ReplyToIsQuote = true
		ctx.ReplyToID = strings.TrimSpace(ref.ServerID)
		ctx.ReplyToBody = strings.TrimSpace(ref.Title)
		if quoted := ref.MessageItem; quoted != nil {
			ctx.ReplyToID = firstNonEmpty(ctx.ReplyToID, quoted.MsgID)
			body := messageBody([]MessageItem{*quoted})
			if body != "" {
				if ctx.ReplyToBody != "" {
					ctx.ReplyToBody += " | "
				}
				ctx.ReplyToBody += body
				if ref.PartialText != nil {
					ctx.ReplyToQuoteText, _ = ResolvePartialQuote(body, *ref.PartialText)
				}
			}
		}
		return
	}
}
