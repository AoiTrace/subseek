package tgbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const defaultTelegramAPIBase = "https://api.telegram.org"

// Client is a minimal stdlib HTTP client for the Telegram Bot API.
type Client struct {
	apiBase    string
	httpClient *http.Client
}

// NewClient constructs a Telegram Bot API client.
func NewClient(apiBase string) *Client {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = defaultTelegramAPIBase
	}
	return &Client{
		apiBase: base,
		httpClient: &http.Client{
			Timeout: 35 * time.Second,
		},
	}
}

// InlineKeyboardButton represents a button in a Telegram inline keyboard.
type InlineKeyboardButton struct {
	Text         string      `json:"text"`
	URL          string      `json:"url,omitempty"`
	CallbackData string      `json:"callback_data,omitempty"`
	WebApp       *WebAppInfo `json:"web_app,omitempty"`
}

// WebAppInfo opens a Telegram Mini App URL.
type WebAppInfo struct {
	URL string `json:"url"`
}

// InlineKeyboardMarkup carries rows of inline keyboard buttons.
type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineKeyboardButton `json:"inline_keyboard"`
}

// SendMessageRequest defines a Bot API sendMessage payload.
type SendMessageRequest struct {
	ChatID      any                   `json:"chat_id"`
	Text        string                `json:"text"`
	ParseMode   string                `json:"parse_mode,omitempty"`
	DisableLink bool                  `json:"disable_web_page_preview,omitempty"`
	ReplyMarkup *InlineKeyboardMarkup `json:"reply_markup,omitempty"`
}

// BotUser describes a Telegram bot or user account.
type BotUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

// Message represents an incoming Telegram message subset.
type Message struct {
	MessageID int64   `json:"message_id"`
	From      *BotUser `json:"from"`
	Chat      struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	} `json:"chat"`
	Text string `json:"text"`
}

// CallbackQuery represents an inline keyboard callback click.
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    *BotUser `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

// Update represents one incoming Telegram Bot update.
type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message"`
	CallbackQuery *CallbackQuery `json:"callback_query"`
}

type apiEnvelope struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	ErrorCode   int             `json:"error_code"`
}

func (c *Client) call(ctx context.Context, token, method string, payload any, out any) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return ErrBotDisabled
	}
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("marshal %s: %w", method, err)
		}
		body = bytes.NewReader(raw)
	}
	endpoint := fmt.Sprintf("%s/bot%s/%s", c.apiBase, token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return fmt.Errorf("create %s request: %w", method, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("telegram %s request: %w", method, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read %s response: %w", method, err)
	}
	var env apiEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return fmt.Errorf("telegram %s HTTP %d invalid JSON", method, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK || !env.OK {
		desc := env.Description
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("telegram %s error (%d): %s", method, env.ErrorCode, desc)
	}
	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return nil
}

// GetMe fetches the bot identity.
func (c *Client) GetMe(ctx context.Context, token string) (BotUser, error) {
	var user BotUser
	err := c.call(ctx, token, "getMe", nil, &user)
	return user, err
}

// SendMessage sends a message to a user or group/channel chat ID.
func (c *Client) SendMessage(ctx context.Context, token string, req SendMessageRequest) error {
	if req.ParseMode == "" {
		req.ParseMode = "HTML"
	}
	return c.call(ctx, token, "sendMessage", req, nil)
}

// AnswerCallbackQuery acknowledges an inline keyboard button press.
func (c *Client) AnswerCallbackQuery(ctx context.Context, token, callbackID, text string) error {
	return c.call(ctx, token, "answerCallbackQuery", map[string]any{
		"callback_query_id": callbackID,
		"text":              text,
	}, nil)
}

// GetUpdates fetches pending updates in long-polling mode.
func (c *Client) GetUpdates(ctx context.Context, token string, offset int64, timeoutSec int) ([]Update, error) {
	if timeoutSec <= 0 {
		timeoutSec = 25
	}
	payload := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"allowed_updates": []string{"message", "callback_query"},
	}
	var updates []Update
	err := c.call(ctx, token, "getUpdates", payload, &updates)
	return updates, err
}

// SetWebhook registers a Telegram Bot webhook endpoint with optional secret token.
func (c *Client) SetWebhook(ctx context.Context, token, webhookURL, secretToken string) error {
	payload := map[string]any{
		"url":             webhookURL,
		"allowed_updates": []string{"message", "callback_query"},
	}
	if strings.TrimSpace(secretToken) != "" {
		payload["secret_token"] = strings.TrimSpace(secretToken)
	}
	return c.call(ctx, token, "setWebhook", payload, nil)
}

// DeleteWebhook removes any active webhook (used before enabling long-polling).
func (c *Client) DeleteWebhook(ctx context.Context, token string) error {
	return c.call(ctx, token, "deleteWebhook", map[string]any{"drop_pending_updates": false}, nil)
}
