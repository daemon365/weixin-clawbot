package weixin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/mdp/qrterminal/v3"
)

const (
	DefaultBaseURL           = "https://ilinkai.weixin.qq.com"
	DefaultBotType           = "3"
	DefaultQRSessionTTL      = 5 * time.Minute
	DefaultQRLongPollTimeout = 35 * time.Second
	DefaultLoginTimeout      = 8 * time.Minute
	DefaultPollInterval      = time.Second
	DefaultMaxQRRefresh      = 3
)

var (
	// ErrVerifyCodeRequired means Weixin requested a pairing code but no code was provided.
	ErrVerifyCodeRequired = errors.New("Weixin pairing code required: set Options.VerifyCode")
	// ErrAlreadyConnected means the existing credentials remain valid and no new token was issued.
	ErrAlreadyConnected = errors.New("Weixin bot already connected")
)

type Options struct {
	BaseURL           string
	BotType           string
	RouteTag          string
	HTTPClient        *http.Client
	Output            io.Writer
	QRSessionTTL      time.Duration
	QRLongPollTimeout time.Duration
	PollInterval      time.Duration
	MaxQRRefresh      int
	// LocalTokenList contains existing bot tokens to send during QR requests,
	// newest first. Only the first ten non-empty tokens are sent.
	LocalTokenList []string
	// VerifyCode supplies the digits shown in Weixin. Retry is true when the
	// server rejected the previous code. The callback should honor ctx.
	VerifyCode func(ctx context.Context, retry bool) (string, error)
}

type Client struct {
	baseURL           string
	botType           string
	routeTag          string
	httpClient        *http.Client
	output            io.Writer
	qrSessionTTL      time.Duration
	qrLongPollTimeout time.Duration
	pollInterval      time.Duration
	maxQRRefresh      int
	localTokenList    []string
	verifyCode        func(context.Context, bool) (string, error)
}

type LoginSession struct {
	SessionKey  string
	AccountHint string
	QRCode      string
	QRContent   string
	StartedAt   time.Time
}

type InteractiveLoginOptions struct {
	AccountHint string
	Timeout     time.Duration
	Output      io.Writer
	SaveDir     string
}

type WaitOptions struct {
	Timeout time.Duration
	Output  io.Writer
	SaveDir string
}

type Account struct {
	AccountID string `json:"account_id"`
	BotToken  string `json:"bot_token"`
	BaseURL   string `json:"base_url,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	SavedAt   string `json:"saved_at,omitempty"`
}

type qrCodeResponse struct {
	QRCode       string `json:"qrcode"`
	QRCodeImgRaw string `json:"qrcode_img_content"`
}

type qrStatusResponse struct {
	Status       string `json:"status"`
	RedirectHost string `json:"redirect_host"`
	BotToken     string `json:"bot_token"`
	AccountID    string `json:"ilink_bot_id"`
	BaseURL      string `json:"baseurl"`
	UserID       string `json:"ilink_user_id"`
}

func NewClient(opts Options) *Client {
	baseURL := strings.TrimSpace(opts.BaseURL)
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}

	botType := strings.TrimSpace(opts.BotType)
	if botType == "" {
		botType = DefaultBotType
	}

	var httpClient http.Client
	if opts.HTTPClient != nil {
		httpClient = *opts.HTTPClient
	}
	// QR redirects are handled in the protocol. Do not replay local tokens
	// or forward pairing codes on ordinary HTTP redirects by default.
	if httpClient.CheckRedirect == nil {
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}

	tokens := make([]string, 0, 10)
	for _, token := range opts.LocalTokenList {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		tokens = append(tokens, token)
		if len(tokens) == 10 {
			break
		}
	}

	output := opts.Output
	if output == nil {
		output = os.Stdout
	}

	qrSessionTTL := opts.QRSessionTTL
	if qrSessionTTL <= 0 {
		qrSessionTTL = DefaultQRSessionTTL
	}

	qrLongPollTimeout := opts.QRLongPollTimeout
	if qrLongPollTimeout <= 0 {
		qrLongPollTimeout = DefaultQRLongPollTimeout
	}

	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}

	maxQRRefresh := opts.MaxQRRefresh
	if maxQRRefresh <= 0 {
		maxQRRefresh = DefaultMaxQRRefresh
	}

	return &Client{
		baseURL:           baseURL,
		botType:           botType,
		routeTag:          strings.TrimSpace(opts.RouteTag),
		httpClient:        &httpClient,
		output:            output,
		qrSessionTTL:      qrSessionTTL,
		qrLongPollTimeout: qrLongPollTimeout,
		pollInterval:      pollInterval,
		maxQRRefresh:      maxQRRefresh,
		localTokenList:    tokens,
		verifyCode:        opts.VerifyCode,
	}
}

func (c *Client) StartLogin(ctx context.Context, accountHint string) (*LoginSession, error) {
	resp, err := c.fetchQRCode(ctx)
	if err != nil {
		return nil, err
	}

	return &LoginSession{
		SessionKey:  randomSessionKey(),
		AccountHint: strings.TrimSpace(accountHint),
		QRCode:      resp.QRCode,
		QRContent:   resp.QRCodeImgRaw,
		StartedAt:   time.Now(),
	}, nil
}

func (c *Client) LoginInteractive(ctx context.Context, opts InteractiveLoginOptions) (*Account, error) {
	session, err := c.StartLogin(ctx, opts.AccountHint)
	if err != nil {
		return nil, err
	}

	out := opts.Output
	if out == nil {
		out = c.output
	}

	if out != nil {
		fmt.Fprintln(out, "使用微信扫描以下二维码，以完成连接：")
		if err := PrintQRCode(out, session.QRContent); err != nil {
			fmt.Fprintf(out, "二维码内容: %s\n", session.QRContent)
		}
		fmt.Fprintln(out)
		fmt.Fprintln(out, "等待连接结果...")
	}

	return c.WaitLogin(ctx, session, WaitOptions{
		Timeout: opts.Timeout,
		Output:  out,
		SaveDir: opts.SaveDir,
	})
}

func (c *Client) WaitLogin(ctx context.Context, session *LoginSession, opts WaitOptions) (*Account, error) {
	if session == nil {
		return nil, fmt.Errorf("login session is nil")
	}
	if time.Since(session.StartedAt) > c.qrSessionTTL {
		return nil, fmt.Errorf("login session expired")
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultLoginTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	output := opts.Output
	if output == nil {
		output = c.output
	}

	qrRefreshCount := 1
	scannedPrinted := false
	pollURL := c.baseURL
	var verifyCode string

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		status, err := c.pollQRStatus(ctx, pollURL, session.QRCode, verifyCode)
		if err != nil {
			return nil, err
		}

		switch status.Status {
		case "wait":
		case "scaned_but_redirect":
			if host := status.RedirectHost; host != "" {
				redirect, err := url.Parse("https://" + host)
				if err != nil || redirect.Host != host || !strings.HasSuffix(strings.ToLower(host), ".weixin.qq.com") {
					return nil, fmt.Errorf("invalid QR redirect_host")
				}
				pollURL = redirect.String()
			}
		case "need_verifycode":
			if c.verifyCode == nil {
				return nil, ErrVerifyCodeRequired
			}
			code, err := c.verifyCode(ctx, verifyCode != "")
			if err != nil {
				return nil, fmt.Errorf("read pairing code: %w", err)
			}
			verifyCode = strings.TrimSpace(code)
			if verifyCode == "" {
				return nil, ErrVerifyCodeRequired
			}
			continue
		case "scaned":
			verifyCode = ""
			if !scannedPrinted && output != nil {
				fmt.Fprintln(output, "已扫码，请在微信里确认登录。")
				scannedPrinted = true
			}
		case "expired", "verify_code_blocked":
			qrRefreshCount++
			if qrRefreshCount > c.maxQRRefresh {
				if status.Status == "verify_code_blocked" {
					return nil, fmt.Errorf("login blocked: too many incorrect pairing codes")
				}
				return nil, fmt.Errorf("login timeout: QR code expired too many times")
			}
			refreshed, err := c.fetchQRCode(ctx)
			if err != nil {
				return nil, fmt.Errorf("refresh QR code: %w", err)
			}
			session.QRCode = refreshed.QRCode
			session.QRContent = refreshed.QRCodeImgRaw
			session.StartedAt = time.Now()
			scannedPrinted = false
			pollURL = c.baseURL
			verifyCode = ""
			if output != nil {
				fmt.Fprintf(output, "二维码已更新，请重新扫描。(%d/%d)\n", qrRefreshCount, c.maxQRRefresh)
				if err := PrintQRCode(output, session.QRContent); err != nil {
					fmt.Fprintf(output, "二维码内容: %s\n", session.QRContent)
				}
				fmt.Fprintln(output)
			}
		case "binded_redirect":
			return nil, ErrAlreadyConnected
		case "confirmed":
			if strings.TrimSpace(status.AccountID) == "" {
				return nil, fmt.Errorf("login confirmed but ilink_bot_id is missing")
			}
			if strings.TrimSpace(status.BotToken) == "" {
				return nil, fmt.Errorf("login confirmed but bot_token is missing")
			}
			account := &Account{
				AccountID: status.AccountID,
				BotToken:  status.BotToken,
				BaseURL:   firstNonEmpty(status.BaseURL, c.baseURL),
				UserID:    status.UserID,
				SavedAt:   time.Now().UTC().Format(time.RFC3339),
			}
			if opts.SaveDir != "" {
				if _, err := SaveAccount(opts.SaveDir, account); err != nil {
					return nil, fmt.Errorf("save account: %w", err)
				}
			}
			if output != nil {
				fmt.Fprintln(output, "与微信连接成功。")
			}
			return account, nil
		default:
			return nil, fmt.Errorf("unexpected QR status %q", status.Status)
		}

		if err := sleepContext(ctx, c.pollInterval); err != nil {
			return nil, err
		}
	}
}

func PrintQRCode(w io.Writer, content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("QR content is empty")
	}
	cfg := qrterminal.Config{
		HalfBlocks: true,
		Level:      qrterminal.M,
		Writer:     w,
		QuietZone:  1,
	}
	qrterminal.GenerateWithConfig(content, cfg)
	return nil
}

func (c *Client) fetchQRCode(ctx context.Context) (*qrCodeResponse, error) {
	api := NewAPIClient(APIOptions{BaseURL: c.baseURL, RouteTag: c.routeTag, HTTPClient: c.httpClient})
	endpoint := "ilink/bot/get_bot_qrcode?bot_type=" + url.QueryEscape(c.botType)
	payload := map[string]any{"local_token_list": c.localTokenList}
	var resp qrCodeResponse
	if err := api.postJSON(ctx, endpoint, payload, 0, &resp); err != nil {
		return nil, fmt.Errorf("fetch QR code: %w", err)
	}
	if resp.QRCode == "" || resp.QRCodeImgRaw == "" {
		return nil, fmt.Errorf("fetch QR code: empty QR payload")
	}
	return &resp, nil
}

func (c *Client) pollQRStatus(ctx context.Context, baseURL, qrCode, verifyCode string) (*qrStatusResponse, error) {
	endpoint, err := joinURL(baseURL, "/ilink/bot/get_qrcode_status")
	if err != nil {
		return nil, err
	}

	query := endpoint.Query()
	query.Set("qrcode", qrCode)
	if verifyCode != "" {
		query.Set("verify_code", verifyCode)
	}
	endpoint.RawQuery = query.Encode()

	pollCtx, cancel := context.WithTimeout(ctx, c.qrLongPollTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	for key, value := range buildCommonHeaders(c.routeTag, "") {
		req.Header.Set(key, value)
	}

	var resp qrStatusResponse
	if err := c.doJSON(req, &resp); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A long poll may outlive a gateway or a network connection.
		var networkErr net.Error
		var status qrHTTPStatus
		if errorsIsTimeout(err) || errors.As(err, &networkErr) || (errors.As(err, &status) && status >= 500) {
			return &qrStatusResponse{Status: "wait"}, nil
		}
		return nil, fmt.Errorf("poll QR status: %w", err)
	}
	return &resp, nil
}

type qrHTTPStatus int

func (s qrHTTPStatus) Error() string { return fmt.Sprintf("unexpected status %d", s) }

func (c *Client) doJSON(req *http.Request, out any) error {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		// The request URL can include the QR challenge and verification code.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			return urlErr.Err
		}
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return qrHTTPStatus(resp.StatusCode)
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode JSON: %w", err)
	}
	return nil
}

func joinURL(base, pathPart string) (*url.URL, error) {
	baseURL, err := url.Parse(strings.TrimRight(base, "/") + "/")
	if err != nil {
		return nil, fmt.Errorf("parse base URL: %w", err)
	}
	ref, err := url.Parse(strings.TrimLeft(pathPart, "/"))
	if err != nil {
		return nil, fmt.Errorf("parse path: %w", err)
	}
	return baseURL.ResolveReference(ref), nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func randomSessionKey() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("session-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func errorsIsTimeout(err error) bool {
	if err == nil {
		return false
	}
	if strings.Contains(err.Error(), "context deadline exceeded") {
		return true
	}
	return false
}
