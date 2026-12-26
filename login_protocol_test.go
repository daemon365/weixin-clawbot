package weixin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLoginQRTokenList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		input, want []string
	}{
		{"default", nil, []string{}},
		{
			"most recent first",
			[]string{" a ", "", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"},
			[]string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Query().Get("bot_type") != DefaultBotType {
					t.Errorf("unexpected QR request %s %s", r.Method, r.URL)
				}
				if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("iLink-App-Id") != "bot" || r.Header.Get("Authorization") != "" {
					t.Errorf("unexpected QR request headers: %v", r.Header)
				}
				var body struct {
					Tokens []string `json:"local_token_list"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Tokens == nil || !slices.Equal(body.Tokens, tc.want) {
					t.Errorf("local_token_list = %v, want %v (err=%v)", body.Tokens, tc.want, err)
				}
				io.WriteString(w, `{"qrcode":"qr","qrcode_img_content":"weixin://qr"}`)
			}))
			defer server.Close()

			client := NewClient(Options{BaseURL: server.URL, LocalTokenList: tc.input})
			if _, err := client.StartLogin(context.Background(), ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLoginDoesNotForwardLocalTokens(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/replay" {
			t.Error("QR POST was replayed on an HTTP redirect")
			return
		}
		http.Redirect(w, r, "/replay", http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	client := NewClient(Options{BaseURL: server.URL, LocalTokenList: []string{"token"}})
	if _, err := client.StartLogin(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("unexpected QR redirect error: %v", err)
	}
}

func TestLoginPairingAndRedirect(t *testing.T) {
	t.Parallel()
	const origin, region = "ilinkai.weixin.qq.com", "region.weixin.qq.com"
	steps := []struct {
		host, code, response string
	}{
		{origin, "", `{"status":"scaned_but_redirect","redirect_host":"region.weixin.qq.com"}`},
		{region, "", `{"status":"need_verifycode"}`},
		{region, "0001", `{"status":"need_verifycode"}`},
		{region, "0002", `{"status":"scaned"}`},
		{region, "", `{"status":"confirmed","ilink_bot_id":"bot","bot_token":"token"}`},
	}
	var polls int
	var retries []bool
	client := NewClient(Options{
		PollInterval: time.Millisecond,
		RouteTag:     "test",
		Output:       io.Discard,
		VerifyCode: func(ctx context.Context, retry bool) (string, error) {
			retries = append(retries, retry)
			if retry {
				return "0002", nil
			}
			return " 0001 ", nil
		},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if polls >= len(steps) {
				t.Fatal("unexpected extra poll")
			}
			step := steps[polls]
			polls++
			if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != step.host ||
				req.URL.Query().Get("qrcode") != "qr+/" || req.URL.Query().Get("verify_code") != step.code {
				t.Fatalf("unexpected poll %d: %s %s", polls, req.Method, req.URL)
			}
			if req.Header.Get("iLink-App-Id") != "bot" || req.Header.Get("SKRouteTag") != "test" ||
				req.Header.Get("iLink-App-ClientVersion") != buildCommonHeaders("", DefaultChannelVersion)["iLink-App-ClientVersion"] {
				t.Fatalf("unexpected polling headers %v", req.Header)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(step.response))}, nil
		})},
	})
	account, err := client.WaitLogin(context.Background(), &LoginSession{QRCode: "qr+/", StartedAt: time.Now()}, WaitOptions{Timeout: time.Second})
	if err != nil || account.AccountID != "bot" || !slices.Equal(retries, []bool{false, true}) {
		t.Fatalf("pairing: account=%v retries=%v err=%v", account, retries, err)
	}
}

func TestLoginBlockedCodeRefreshAndGatewayRetry(t *testing.T) {
	t.Parallel()
	var polls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ilink/bot/get_bot_qrcode" {
			io.WriteString(w, `{"qrcode":"fresh","qrcode_img_content":"weixin://fresh"}`)
			return
		}
		polls++
		switch polls {
		case 1:
			w.WriteHeader(524)
		case 2:
			io.WriteString(w, `{"status":"need_verifycode"}`)
		case 3:
			io.WriteString(w, `{"status":"verify_code_blocked"}`)
		default:
			if r.URL.Query().Get("qrcode") != "fresh" || r.URL.Query().Has("verify_code") {
				t.Errorf("unexpected request after refresh %s", r.URL)
			}
			io.WriteString(w, `{"status":"binded_redirect"}`)
		}
	}))
	defer server.Close()
	client := NewClient(Options{
		BaseURL:      server.URL,
		Output:       io.Discard,
		PollInterval: time.Millisecond,
		VerifyCode:   func(context.Context, bool) (string, error) { return "1234", nil },
	})
	session := &LoginSession{QRCode: "old", StartedAt: time.Now()}
	account, err := client.WaitLogin(context.Background(), session, WaitOptions{Timeout: time.Second})
	if !errors.Is(err, ErrAlreadyConnected) || account != nil || session.QRCode != "fresh" {
		t.Fatalf("already bound: account=%v session=%v err=%v", account, session, err)
	}
}

func TestLoginUntrustedRedirectAndMissingCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, response string
		want           error
	}{
		{"missing callback", `{"status":"need_verifycode"}`, ErrVerifyCodeRequired},
		{"wrong domain", `{"status":"scaned_but_redirect","redirect_host":"weixin.qq.com.example.org"}`, nil},
		{"path injection", `{"status":"scaned_but_redirect","redirect_host":"example.org/r.weixin.qq.com"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := NewClient(Options{HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "ilinkai.weixin.qq.com" {
					t.Fatal("untrusted host contacted")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.response))}, nil
			})}})
			_, err := client.WaitLogin(context.Background(), &LoginSession{QRCode: "qr", StartedAt: time.Now()}, WaitOptions{Timeout: time.Second})
			if tc.want != nil {
				if !errors.Is(err, tc.want) {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "invalid QR redirect_host") {
				t.Fatalf("unexpected redirect error: %v", err)
			}
		})
	}
}

func TestLoginPollDeadlineAndRedaction(t *testing.T) {
	t.Parallel()
	client := NewClient(Options{HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Has("verify_code") {
			return nil, errors.New("transport failure")
		}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}})
	_, err := client.pollQRStatus(context.Background(), client.baseURL, "private-qr", "private-code")
	if err == nil || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected poll error: %v", err)
	}
	_, err = client.WaitLogin(context.Background(), &LoginSession{QRCode: "qr", StartedAt: time.Now()}, WaitOptions{Timeout: 10 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unexpected poll timeout: %v", err)
	}
}

func TestLoginQRRequestErrorDoesNotEchoTokens(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.Copy(w, r.Body)
	}))
	defer server.Close()
	client := NewClient(Options{BaseURL: server.URL, LocalTokenList: []string{"private-token"}})
	if _, err := client.StartLogin(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "400") || strings.Contains(err.Error(), "private-token") {
		t.Fatalf("unexpected QR error: %v", err)
	}
}
