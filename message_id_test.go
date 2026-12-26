package weixin

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetUpdatesLosslessIDsAndQuotedText(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"msgs":[
          {"message_id":18446744073709551615, "item_list":[{
            "type":1, "msg_id":9007199254740993, "text_item":{"text":"reply"},
            "ref_msg":{"svr_id":18446744073709551614,"title":"title",
                       "partial_text":{"start":"这","end":"句","startindex":0,"endindex":0},
                       "message_item":{"type":1,"msg_id":"quoted","text_item":{"text":"只引用这一句。"}}}
          }]},
          {"message_id":"42"},
          {"message_id":100},
          {"item_list":[{"msg_id":1234,"ref_msg":{"svr_id":"id-only"}}]}
        ]}`)
	}))
	defer server.Close()
	updates, err := NewAPIClient(APIOptions{BaseURL: server.URL}).GetUpdates(t.Context(), GetUpdatesRequest{}, 0)
	if err != nil || len(updates.Messages) != 4 {
		t.Fatalf("getUpdates: %+v, err=%v", updates, err)
	}
	for i, want := range []string{"18446744073709551615", "42", "100", "1234"} {
		msg := updates.Messages[i]
		if msg.ServerMessageID() != want {
			t.Errorf("msg %d ID %q, want %s", i, msg.ServerMessageID(), want)
		}
		data, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		var restored WeixinMessage
		if err := json.Unmarshal(data, &restored); err != nil || restored.ServerMessageID() != want {
			t.Errorf("failed round trip %s: %+v, %v", data, restored, err)
		}
	}
	if updates.Messages[1].MessageID != 42 || updates.Messages[2].MessageID != 100 {
		t.Errorf("legacy MessageID missing: %v", updates.Messages)
	}
	msg := updates.Messages[0]
	ctx := WeixinMessageToContext(msg, "bot", nil)
	if ctx.Body != "reply" || msg.ItemList[0].MsgID != "9007199254740993" || ctx.MessageSIDFull != "18446744073709551615" ||
		!ctx.ReplyToIsQuote || ctx.ReplyToID != "18446744073709551614" || ctx.ReplyToBody != "title | 只引用这一句。" || ctx.ReplyToQuoteText != "这一句" {
		t.Fatalf("quote context: %+v", ctx)
	}
	ctx = WeixinMessageToContext(updates.Messages[3], "bot", nil)
	if !ctx.ReplyToIsQuote || ctx.ReplyToID != "id-only" || ctx.ReplyToBody != "" {
		t.Errorf("ID-only quote: %+v", ctx)
	}
}

func TestInvalidMessageIDs(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{"message_id":1.1}`, `{"message_id":true}`, `{"item_list":[{"msg_id":{}}]}`} {
		var msg WeixinMessage
		if err := json.Unmarshal([]byte(raw), &msg); err == nil {
			t.Errorf("accepted invalid message ID in %s", raw)
		}
	}
}

func TestResolvePartialQuote(t *testing.T) {
	t.Parallel()
	const text = "one-two; one-three; end;"
	for _, tc := range []struct {
		partial PartialText
		want    string
	}{
		{PartialText{Start: "one", StartIndex: 1, End: ";", EndIndex: 1}, "one-three;"},
		{PartialText{Start: "one", StartIndex: 1, End: ";", EndIndex: 0}, "one-three;"},
		{PartialText{Start: "one", StartIndex: 1, End: ";", EndIndex: 1, QuoteMD5: "b09d3e15fa3866876f5114ac3429effc"}, "one-three; end;"},
		{PartialText{Start: "one", End: ";", QuoteMD5: "does not match"}, ""},
		{PartialText{Start: "one", StartIndex: 2, End: ";"}, ""},
		{PartialText{Start: "one", End: ";", EndIndex: -1}, ""},
		{PartialText{}, ""},
	} {
		if got, ok := ResolvePartialQuote(text, tc.partial); got != tc.want || ok != (tc.want != "") {
			t.Errorf("selection %+v: %q %v, want %q", tc.partial, got, ok, tc.want)
		}
	}
}

func TestMessageContextSeparatesQuotedMedia(t *testing.T) {
	t.Parallel()
	for kind, want := range map[int]string{MessageItemTypeImage: "[图片]", MessageItemTypeVideo: "[视频]", MessageItemTypeVoice: "[语音]", MessageItemTypeFile: "[文件]"} {
		msg := WeixinMessage{ItemList: []MessageItem{{
			Type: MessageItemTypeVoice, VoiceItem: &VoiceItem{Text: "voice transcript"},
			RefMessage: &RefMessage{MessageItem: &MessageItem{Type: kind, MsgID: "quoted"}},
		}}}
		ctx := WeixinMessageToContext(msg, "bot", nil)
		if ctx.Body != "voice transcript" || ctx.ReplyToID != "quoted" || ctx.ReplyToBody != want {
			t.Errorf("unexpected media quote: %+v", ctx)
		}
	}
}
