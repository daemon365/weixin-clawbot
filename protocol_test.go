package weixin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBotAgentAndClientVersion(t *testing.T) {
	t.Parallel()
	for input, want := range map[string]string{
		"":                    "OpenClaw",
		"bad 中文/1 (unpaired)": "OpenClaw",
		" Example/1.2+3  (CLI on Linux) ignored B/2 ": "Example/1.2+3 (CLI on Linux) B/2",
		"App/1 (换行) X/3":                              "App/1 X/3",
		"App/1 (unclosed Invalid/3":                   "App/1",
		"(ignored Fake/2 word) Tool/2":                "Tool/2",
		strings.Repeat("X/1 ", 70):                    strings.TrimSpace(strings.Repeat("X/1 ", 64)),
	} {
		if got := sanitizeBotAgent(input); got != want {
			t.Errorf("sanitizeBotAgent(%q) = %q, want %q", input, got, want)
		}
	}
	for version, want := range map[string]string{
		"": "132106", "test-port": "132106", "1.0.11": "65547", "2.4.10-beta.2": "132106",
	} {
		if got := buildCommonHeaders("", version)["iLink-App-ClientVersion"]; got != want {
			t.Errorf("version %q = %q, want %q", version, got, want)
		}
	}
}

func TestNotifyAndRequestMetadata(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer token" ||
			r.Header.Get("iLink-App-Id") != "bot" || r.Header.Get("iLink-App-ClientVersion") != "65547" || r.ContentLength <= 0 {
			t.Errorf("unexpected notification headers %v", r.Header)
		}
		var body struct {
			BaseInfo BaseInfo `json:"base_info"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			body.BaseInfo != (BaseInfo{ChannelVersion: "1.0.11", BotAgent: "MyApp/1 (test)"}) {
			t.Errorf("notification body: %+v, err=%v", body, err)
		}
		switch r.URL.Path {
		case "/ilink/bot/msg/notifystart":
			io.WriteString(w, `{"ret":0}`)
		case "/ilink/bot/msg/notifystop":
			io.WriteString(w, `{"ret":-1,"errmsg":"denied"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	api := NewAPIClient(APIOptions{BaseURL: server.URL, Token: "token", ChannelVersion: "1.0.11", BotAgent: " MyApp/1 (test) junk "})
	if err := api.NotifyStart(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := api.NotifyStop(t.Context(), time.Second); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("unexpected notifyStop error %v", err)
	}
}

func TestSendMessageResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ response, id, failure string }{
		{`{"ret":0,"message_id":18446744073709551615}`, "18446744073709551615", ""},
		{`{"message_id":"100001"}`, "100001", ""},
		{`{"ret":-1,"errmsg":"send failed"}`, "", "send failed"},
		{`{"errcode":-14}`, "", "errcode=-14"},
		{`not JSON`, "", "decode"},
		{"", "", "empty response"},
		{"null", "", "empty response"},
	} {
		api := NewAPIClient(APIOptions{
			HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.response))}, nil
			})},
		})
		resp, err := api.SendMessageWithResponse(t.Context(), SendMessageRequest{}, 0)
		if tc.failure == "" {
			if err != nil || resp.MessageID != tc.id {
				t.Errorf("response %s: got %+v, err=%v", tc.response, resp, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.failure) {
			t.Errorf("response %s: %v", tc.response, err)
		}
		conversation := NewSender(SenderOptions{API: api}).Conversation(Target{ToUserID: "user", ContextToken: "ctx"})
		if id, err := conversation.SendText(t.Context(), "text"); id != "" || err == nil || !strings.Contains(err.Error(), tc.failure) {
			t.Errorf("rejected send reported id=%s, error=%v", id, err)
		}
	}
}

func TestSendItemWithRunID(t *testing.T) {
	t.Parallel()
	api := new(stubMessageAPI)
	chat := NewSender(SenderOptions{API: api}).Conversation(Target{ToUserID: "user", ContextToken: "token", RunID: "run"})
	for _, item := range []MessageItem{
		{Type: MessageItemTypeToolCallStart, ToolCallStartItem: &ToolCallStartItem{ToolName: "search", ToolCallID: "123"}},
		{Type: MessageItemTypeToolCallResult, IsCompleted: true, ToolCallResultItem: &ToolCallResultItem{ToolName: "search", ToolCallID: "123", Status: "completed"}},
	} {
		id, err := chat.SendItem(t.Context(), item)
		if err != nil || id == "" {
			t.Fatalf("sendItem failed: %v", err)
		}
		msg := api.lastReq.Message
		if msg.RunID != "run" || msg.ClientID != id || len(msg.ItemList) != 1 || msg.ItemList[0] != item {
			t.Fatalf("unexpected progress message: %+v", msg)
		}
		data, err := json.Marshal(msg)
		if err != nil || !strings.Contains(string(data), `"run_id":"run"`) ||
			!strings.Contains(string(data), `"tool_call_id":"123"`) || !strings.Contains(string(data), `"from_user_id":""`) ||
			!strings.Contains(string(data), fmt.Sprintf(`"is_completed":%t`, item.IsCompleted)) {
			t.Fatalf("progress payload %s, err=%v", data, err)
		}
	}
	if _, err := chat.SendText(t.Context(), "done"); err != nil || api.lastReq.Message.RunID != "run" {
		t.Errorf("missing run ID in final text: %v", err)
	}
}

func TestMonitorStopsDuringPoll(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api := NewAPIClient(APIOptions{
		HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			cancel()
			return nil, r.Context().Err()
		})},
	})
	err := Monitor(ctx, MonitorOptions{
		API: api, OnMessages: func(context.Context, []WeixinMessage) error { t.Error("delivered after cancel"); return nil },
		OnError: func(err error) { t.Errorf("reported cancellation as a poll failure: %v", err) },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected monitor result: %v", err)
	}
}
