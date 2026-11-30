package publish

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Telegram sends one message. It is send-only: no polling, no webhook, no buttons (ADR-0010).
type Telegram struct {
	BaseURL string // https://api.telegram.org
	Token   string
	ChatID  string
	HC      *http.Client
}

// Send posts the text (HTML parse mode). Errors never contain the URL, which holds the bot token.
func (t *Telegram) Send(ctx context.Context, text string) error {
	hc := t.HC
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	form := url.Values{"chat_id": {t.ChatID}, "text": {text}, "parse_mode": {"HTML"}, "disable_web_page_preview": {"true"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+"/bot"+t.Token+"/sendMessage", strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("telegram: cannot build the request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("telegram: request failed: %v", ue.Err)
		}
		return errors.New("telegram: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("telegram: HTTP %d", resp.StatusCode)
	}
	return nil
}
