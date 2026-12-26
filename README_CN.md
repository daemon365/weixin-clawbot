<p align="center">
  <a href="https://pkg.go.dev/github.com/daemon365/weixin-clawbot"><img src="https://pkg.go.dev/badge/github.com/daemon365/weixin-clawbot.svg" alt="Go Reference"></a>
  <a href="https://app.codecov.io/gh/daemon365/weixin-clawbot"><img src="https://codecov.io/gh/daemon365/weixin-clawbot/branch/main/graph/badge.svg" alt="Codecov"></a>
</p>

# weixin-clawbot

[English](./README.md)

用 Go 开发微信机器人。扫码登录后，可以通过长轮询接收消息，回复文本、图片、视频或文件，也可以通过 CDN 上传和下载媒体。

本项目是独立的 Go 移植版，参考腾讯为 [OpenClaw](https://github.com/openclaw/openclaw) 开发的[微信插件](https://github.com/Tencent/openclaw-weixin/tree/v2.4.10)（官方 npm 包 `@tencent-weixin/openclaw-weixin@2.4.10`），实现了部分 [iLink Bot 协议](https://github.com/Tencent/openclaw-weixin/blob/v2.4.10/docs/protocol_zh_CN.md)。使用本库无需安装 Node.js 或 OpenClaw。

## 安装

需要 Go 1.24 或更高版本。在 Go 模块目录中运行以下命令即可安装最新发布版。

```bash
go get github.com/daemon365/weixin-clawbot
```

如果发布版尚未包含下例中的 `VerifyCode` 回调，请运行 `go get github.com/daemon365/weixin-clawbot@main` 安装主分支版本。

## 快速开始

将以下代码保存为 `main.go`，运行 `go run .`。用微信扫码登录，若手机显示配对码，按提示在终端输入。给机器人发送 `ping`，它会回复 `pong`。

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
			fmt.Print("请输入微信显示的配对码：")
			var code string
			_, err := fmt.Scanln(&code)
			return code, err
		},
	})
	account, err := client.LoginInteractive(ctx, weixin.InteractiveLoginOptions{SaveDir: dir})
	if err != nil {
		log.Fatal(err)
	}
	log.Println("账号", account.AccountID)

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

## 使用说明

- 示例每次运行都会发起扫码登录。要复用凭证，可用首次登录时打印的账号 ID，将创建客户端和登录的代码替换为 `account, err := weixin.LoadAccount(dir, accountID)`。**账号文件以明文保存机器人令牌，请妥善保管。**
- 可通过 `Options.VerifyCode` 接入自己的配对码输入界面。如果微信要求配对码而应用没有设置回调，登录会返回 `weixin.ErrVerifyCodeRequired`。
- 通过 `MonitorOptions.AllowFrom` 可以限定回调接收哪些发送者的消息。`OnMessages` 返回错误时，监听会停止。
- 回复时，发送者 ID 和上下文令牌应取自同一条收到的消息。要发送本地文件，可调用 `chat.SendMediaFile(ctx, path, caption)`。
- 如需识别已绑定的账号，可通过 `Options.LocalTokenList` 按从新到旧的顺序传入最多 10 个已有令牌。登录返回 `weixin.ErrAlreadyConnected` 时，服务端没有签发新凭证，请复用已保存的账号。
- 用 `msg.ServerMessageID()` 读取完整的入站消息 ID。发送时，`APIClient.SendMessageWithResponse` 可以获取服务端分配的 ID，`Conversation.SendText` 仍返回客户端 ID。
- `WeixinMessageToContext` 将当前正文放在 `Body`，引用信息放在 `ReplyToID`、`ReplyToBody` 和 `ReplyToQuoteText`。若微信只返回引用 ID，需从应用自己的会话记录中查找原文。
- 可通过 `Conversation.SendItem` 和 `Target.RunID` 发送工具调用进度。如需上报在线状态，可主动调用 `APIClient.NotifyStart` 和 `NotifyStop`。
- 完整媒体链接仅接受配置的 CDN 源站或 `*.cdn.weixin.qq.com` 下的 HTTPS 地址。如果微信仅返回查询参数，客户端默认使用 `DefaultCDNBaseURL` 拼接地址。

## 许可证

本项目采用 [MIT 许可证](./LICENSE)。部分代码移植自腾讯微信插件，沿用[上游 MIT 许可证](./LICENSE.tencent)。
