<p align="center">
  <a href="https://pkg.go.dev/github.com/daemon365/weixin-clawbot"><img src="https://pkg.go.dev/badge/github.com/daemon365/weixin-clawbot.svg" alt="Go Reference"></a>
  <a href="https://app.codecov.io/gh/daemon365/weixin-clawbot"><img src="https://codecov.io/gh/daemon365/weixin-clawbot/branch/main/graph/badge.svg" alt="Codecov"></a>
</p>

# weixin-clawbot

[中文文档](./README_CN.md)

Build a Weixin (WeChat) bot in Go. Scan a QR code to sign in, receive messages by long polling, and reply with text, images, videos or files. The library also handles CDN uploads and downloads.

This independent Go port implements parts of the [iLink Bot protocol](https://github.com/Tencent/openclaw-weixin/blob/v2.4.10/docs/protocol.md) used by [Tencent’s Weixin plugin](https://github.com/Tencent/openclaw-weixin/tree/v2.4.10) for [OpenClaw](https://github.com/openclaw/openclaw). The reference npm package is `@tencent-weixin/openclaw-weixin@2.4.10`. The Go library runs without Node.js or OpenClaw.

## Install

The package requires Go 1.24 or later. Run this command in a Go module to install the latest tagged release.

```bash
go get github.com/daemon365/weixin-clawbot
```

If your release lacks the `VerifyCode` callback used below, run `go get github.com/daemon365/weixin-clawbot@main` to use the main branch.

## Quick start

Save the program as `main.go` and run `go run .`. Scan the QR code in Weixin and enter the pairing code if prompted. Send the bot `ping` to get a `pong` reply.

```go
package main

import (
	"context"
	"fmt"
	"log"
	"path/filepath"

	weixin "github.com/daemon365/weixin-clawbot"
)

func main() {
	ctx := context.Background()
	dir := filepath.Join(weixin.ResolveStateDir(), "weixin-clawbot")
	client := weixin.NewClient(weixin.Options{
		VerifyCode: func(context.Context, bool) (string, error) {
			fmt.Print("Enter the code shown in Weixin: ")
			var code string
			_, err := fmt.Scanln(&code)
			return code, err
		},
	})
	account, err := client.LoginInteractive(ctx, weixin.InteractiveLoginOptions{SaveDir: dir})
	if err != nil {
		log.Fatal(err)
	}
	log.Println("Account", account.AccountID)

	api := weixin.NewAPIClient(weixin.APIOptions{
		BaseURL:   account.BaseURL,
		Token:     account.BotToken,
		AccountID: account.AccountID,
	})
	sender := weixin.NewSender(weixin.SenderOptions{API: api})
	err = weixin.Monitor(ctx, weixin.MonitorOptions{
		API:         api,
		AccountID:   account.AccountID,
		SyncBufPath: weixin.SyncBufFilePath(dir, account.AccountID),
		OnMessages: func(ctx context.Context, messages []weixin.WeixinMessage) error {
			for _, msg := range messages {
				if msg.MessageType != weixin.MessageTypeUser || msg.ContextToken == "" ||
					weixin.BodyFromItemList(msg.ItemList) != "ping" {
					continue
				}
				chat := sender.Conversation(weixin.Target{
					ToUserID:     msg.FromUserID,
					ContextToken: msg.ContextToken,
				})
				if _, err := chat.SendText(ctx, "pong"); err != nil {
					return err
				}
			}
			return nil
		},
	})
	if err != nil {
		log.Fatal(err)
	}
}
```

## Using the client

- The example starts a new QR login on each run. To reuse saved credentials, replace the client setup and login with `account, err := weixin.LoadAccount(dir, accountID)`, using the account ID printed on the first run. **Keep account files private.** They contain the bot token in plain text.
- `Options.VerifyCode` lets your app collect the pairing code. If Weixin requests a code and the callback is missing, login returns `weixin.ErrVerifyCodeRequired`.
- `MonitorOptions.AllowFrom` restricts which senders reach your callback. Returning an error from `OnMessages` stops the monitor.
- Use the sender ID and context token from the same incoming message for replies. To send a local file, call `chat.SendMediaFile(ctx, path, caption)`.
- To recognize an existing binding, pass up to ten saved tokens in `Options.LocalTokenList`, newest first. If login returns `weixin.ErrAlreadyConnected`, reuse the saved account. The server did not issue new credentials.
- Use `msg.ServerMessageID()` for the full incoming ID. `APIClient.SendMessageWithResponse` returns the server-assigned ID. `Conversation.SendText` still returns the client ID.
- `WeixinMessageToContext` keeps the current message in `Body` and the quote in `ReplyToID`, `ReplyToBody` and `ReplyToQuoteText`. For ID-only quotes, look up the original in your own conversation history.
- Use `Conversation.SendItem` with `Target.RunID` for tool progress. Call `APIClient.NotifyStart` and `NotifyStop` explicitly if your app reports its online status.
- Full media URLs must use the configured CDN origin or an HTTPS host under `*.cdn.weixin.qq.com`. By default, the client uses `DefaultCDNBaseURL` when iLink supplies only a query parameter.

## License

This project uses the [MIT license](./LICENSE). Portions are adapted from Tencent’s Weixin plugin under its [MIT license](./LICENSE.tencent).
