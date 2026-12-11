package status

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
)

// Push POSTs one snapshot body and returns the HTTP status code. The token and the body are never part of an error.
func Push(ctx context.Context, hc *http.Client, url, token string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("bad ingest URL")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("ingest unreachable")
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}
