// Package weixin provides a Go client for the Weixin iLink bot protocol.
//
// Use [Client.LoginInteractive] with [Options.VerifyCode] for QR login or
// [LoadAccount] to reuse saved credentials. Pass the account's BaseURL,
// BotToken and AccountID to [NewAPIClient]. [Monitor] delivers incoming
// messages, and [Sender.Conversation] binds replies to the sender ID and
// context token of the same incoming message.
//
// [WeixinMessage.ServerMessageID] preserves full server IDs for quoted replies.
// [APIClient.SendMessageWithResponse] returns the server ID for outgoing messages.
package weixin
