package publish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Telegram talks to the Bot API. It sends the incident message and, when one-tap approval is enabled (ADR-0023),
// long-polls for button taps. Outbound HTTPS only: no webhook, so nothing in the cluster accepts Telegram traffic.
type Telegram struct {
	BaseURL string // https://api.telegram.org
	Token   string
	ChatID  string
	HC      *http.Client
}

// Button is one inline keyboard button; Data comes back in the callback (at most 64 bytes).
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

type Update struct {
	UpdateID int64     `json:"update_id"`
	Callback *Callback `json:"callback_query"`
}

type Callback struct {
	ID   string `json:"id"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *struct {
		MessageID int    `json:"message_id"`
		Text      string `json:"text"`
		Chat      struct {
			ID int64 `json:"id"`
		} `json:"chat"`
	} `json:"message"`
	Data string `json:"data"`
}

// call posts one Bot API method. Errors never contain the URL, which holds the bot token.
func (t *Telegram) call(ctx context.Context, hc *http.Client, method string, form url.Values, out any) error {
	if hc == nil {
		hc = t.HC
	}
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+"/bot"+t.Token+"/"+method, strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("telegram: cannot build the request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("telegram %s: request failed: %v", method, redactToken(ue.Err.Error(), t.Token))
		}
		return fmt.Errorf("telegram %s: request failed", method)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegram %s: HTTP %d", method, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		return fmt.Errorf("telegram %s: bad response", method)
	}
	return json.Unmarshal(env.Result, out)
}

func redactToken(s, tok string) string {
	if tok == "" {
		return s
	}
	return strings.ReplaceAll(s, tok, "[token]")
}

// Send posts the text (HTML parse mode).
func (t *Telegram) Send(ctx context.Context, text string) error {
	_, err := t.SendButtons(ctx, text, nil)
	return err
}

// SendButtons posts the text with an inline keyboard (nil rows: none) and returns the message id.
func (t *Telegram) SendButtons(ctx context.Context, text string, rows [][]Button) (int, error) {
	form := url.Values{"chat_id": {t.ChatID}, "text": {text}, "parse_mode": {"HTML"}, "disable_web_page_preview": {"true"}}
	if rows != nil {
		b, _ := json.Marshal(map[string]any{"inline_keyboard": rows})
		form.Set("reply_markup", string(b))
	}
	var msg struct {
		MessageID int `json:"message_id"`
	}
	if err := t.call(ctx, nil, "sendMessage", form, &msg); err != nil {
		return 0, err
	}
	return msg.MessageID, nil
}

// Updates long-polls for button taps only. wait is the server-side long-poll time.
func (t *Telegram) Updates(ctx context.Context, offset int64, wait time.Duration) ([]Update, error) {
	form := url.Values{"offset": {strconv.FormatInt(offset, 10)}, "timeout": {strconv.Itoa(int(wait.Seconds()))}, "allowed_updates": {`["callback_query"]`}}
	var ups []Update
	err := t.call(ctx, &http.Client{Timeout: wait + 20*time.Second}, "getUpdates", form, &ups)
	return ups, err
}

// Answer stops the spinner on the tapped button and shows a short toast.
func (t *Telegram) Answer(ctx context.Context, callbackID, text string) error {
	return t.call(ctx, nil, "answerCallbackQuery", url.Values{"callback_query_id": {callbackID}, "text": {text}}, nil)
}

// Edit replaces a message's text (plain text) and removes or replaces its keyboard (nil rows: removed).
func (t *Telegram) Edit(ctx context.Context, messageID int, text string, rows [][]Button) error {
	form := url.Values{"chat_id": {t.ChatID}, "message_id": {strconv.Itoa(messageID)}, "text": {text}, "disable_web_page_preview": {"true"}}
	if rows == nil {
		rows = [][]Button{}
	}
	b, _ := json.Marshal(map[string]any{"inline_keyboard": rows})
	form.Set("reply_markup", string(b))
	return t.call(ctx, nil, "editMessageText", form, nil)
}
