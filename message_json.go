package weixin

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// iLink sends IDs as either strings or integer literals. Never pass them
// through float64, even for IDs nested inside a quoted message.
type wireID string

func (id *wireID) UnmarshalJSON(data []byte) error {
	if data[0] == '"' || string(data) == "null" {
		return json.Unmarshal(data, (*string)(id))
	}
	if _, err := strconv.ParseUint(string(data), 10, 64); err != nil {
		if _, err := strconv.ParseInt(string(data), 10, 64); err != nil {
			return fmt.Errorf("invalid message ID: %w", err)
		}
	}
	*id = wireID(data)
	return nil
}

func (m *WeixinMessage) UnmarshalJSON(data []byte) error {
	type plain WeixinMessage
	var id wireID
	if err := json.Unmarshal(data, &struct {
		*plain
		ID *wireID `json:"message_id"`
	}{(*plain)(m), &id}); err != nil {
		return err
	}
	// Keep the existing int64 field for callers handling older messages.
	n, err := strconv.ParseInt(string(id), 10, 64)
	if err == nil && strconv.FormatInt(n, 10) == string(id) && n != 0 {
		m.MessageID, m.messageIDText = n, ""
	} else {
		m.MessageID, m.messageIDText = 0, string(id)
	}
	return nil
}

func (m WeixinMessage) MarshalJSON() ([]byte, error) {
	type plain WeixinMessage
	if m.messageIDText == "" || m.MessageID != 0 {
		return json.Marshal(plain(m))
	}
	return json.Marshal(struct {
		plain
		ID string `json:"message_id"`
	}{plain(m), m.messageIDText})
}

// ServerMessageID returns the exact message ID, falling back to the first
// non-empty item ID if the server omitted the top-level ID.
func (m WeixinMessage) ServerMessageID() string {
	if m.MessageID != 0 {
		return strconv.FormatInt(m.MessageID, 10)
	}
	if m.messageIDText != "" {
		return m.messageIDText
	}
	for _, item := range m.ItemList {
		if id := strings.TrimSpace(item.MsgID); id != "" {
			return id
		}
	}
	return ""
}

func (item *MessageItem) UnmarshalJSON(data []byte) error {
	type plain MessageItem
	return json.Unmarshal(data, &struct {
		*plain
		ID *wireID `json:"msg_id"`
	}{(*plain)(item), (*wireID)(&item.MsgID)})
}

func (item MessageItem) MarshalJSON() ([]byte, error) {
	type plain MessageItem
	if item.Type == MessageItemTypeToolCallStart || item.Type == MessageItemTypeToolCallResult {
		// The start event must explicitly carry is_completed=false.
		return json.Marshal(struct {
			plain
			IsCompleted bool `json:"is_completed"`
		}{plain(item), item.IsCompleted})
	}
	return json.Marshal(plain(item))
}

func (ref *RefMessage) UnmarshalJSON(data []byte) error {
	type plain RefMessage
	return json.Unmarshal(data, &struct {
		*plain
		ID *wireID `json:"svr_id"`
	}{(*plain)(ref), (*wireID)(&ref.ServerID)})
}

func (resp *SendMessageResponse) UnmarshalJSON(data []byte) error {
	type plain SendMessageResponse
	return json.Unmarshal(data, &struct {
		*plain
		ID *wireID `json:"message_id"`
	}{(*plain)(resp), (*wireID)(&resp.MessageID)})
}
