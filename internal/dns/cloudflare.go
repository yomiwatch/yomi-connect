package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const defaultCloudflareURL = "https://api.cloudflare.com/client/v4"

// Cloudflare is a Provider backed by the Cloudflare DNS API.
type Cloudflare struct {
	token, zoneID, baseURL string
	client                 *http.Client
	// mu serialises every read-then-write, so concurrent calls cannot add
	// duplicate A records or exceed MaxTXT.
	mu sync.Mutex
}

// NewCloudflare creates a Cloudflare provider. An empty baseURL means the
// public Cloudflare API.
func NewCloudflare(token, zoneID string, baseURL string) *Cloudflare {
	if baseURL == "" {
		baseURL = defaultCloudflareURL
	}
	return &Cloudflare{
		token:   token,
		zoneID:  zoneID,
		baseURL: strings.TrimRight(baseURL, "/"),
		client:  &http.Client{Timeout: 10 * time.Second},
	}
}

type cfRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
}

type cfResponse struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result json.RawMessage `json:"result"`
}

func (c *Cloudflare) do(ctx context.Context, method, path string, body any) (json.RawMessage, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("cloudflare: %w", err)
	}
	var out cfResponse
	jsonErr := json.Unmarshal(raw, &out)
	if resp.StatusCode >= 400 || jsonErr != nil || !out.Success {
		msgs := make([]string, 0, len(out.Errors))
		for _, e := range out.Errors {
			msgs = append(msgs, e.Message)
		}
		msg := strings.Join(msgs, "; ")
		if msg == "" {
			msg = fmt.Sprintf("status %d", resp.StatusCode)
		}
		return nil, fmt.Errorf("cloudflare: %s", msg)
	}
	return out.Result, nil
}

func (c *Cloudflare) recordsPath() string {
	return "/zones/" + url.PathEscape(c.zoneID) + "/dns_records"
}

func (c *Cloudflare) find(ctx context.Context, typ, name, content string) ([]cfRecord, error) {
	q := url.Values{"type": {typ}, "name": {name}}
	if content != "" {
		q.Set("content", content)
	}
	res, err := c.do(ctx, http.MethodGet, c.recordsPath()+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var recs []cfRecord
	if err := json.Unmarshal(res, &recs); err != nil {
		return nil, fmt.Errorf("cloudflare: invalid response: %w", err)
	}
	return recs, nil
}

func recordBody(typ, name, content string) map[string]any {
	return map[string]any{"type": typ, "name": name, "content": content, "ttl": 60, "proxied": false}
}

func (c *Cloudflare) SetA(ctx context.Context, name, ip string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	recs, err := c.find(ctx, "A", name, "")
	if err != nil {
		return err
	}
	body := recordBody("A", name, ip)
	if len(recs) == 0 {
		_, err = c.do(ctx, http.MethodPost, c.recordsPath(), body)
		return err
	}
	if _, err := c.do(ctx, http.MethodPut, c.recordsPath()+"/"+url.PathEscape(recs[0].ID), body); err != nil {
		return err
	}
	// Remove leftover A records (e.g. from an earlier partial attempt), so
	// the name points to exactly one address.
	for _, r := range recs[1:] {
		if _, err := c.do(ctx, http.MethodDelete, c.recordsPath()+"/"+url.PathEscape(r.ID), nil); err != nil {
			return err
		}
	}
	return nil
}

// txtContent strips any quotes Cloudflare may put around TXT content.
func txtContent(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func (c *Cloudflare) SetTXT(ctx context.Context, name, value string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	recs, err := c.find(ctx, "TXT", name, "")
	if err != nil {
		return err
	}
	for _, r := range recs {
		if txtContent(r.Content) == value {
			return nil
		}
	}
	if len(recs) >= MaxTXT {
		return ErrTooManyTXT
	}
	_, err = c.do(ctx, http.MethodPost, c.recordsPath(), recordBody("TXT", name, value))
	return err
}

func (c *Cloudflare) DeleteTXT(ctx context.Context, name, value string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deleteAll(ctx, "TXT", name, value)
}

func (c *Cloudflare) DeleteA(ctx context.Context, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deleteAll(ctx, "A", name, "")
}

func (c *Cloudflare) ClearTXT(ctx context.Context, name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deleteAll(ctx, "TXT", name, "")
}

// deleteAll deletes every typ record of name (with content, if not empty).
// Call with c.mu held.
func (c *Cloudflare) deleteAll(ctx context.Context, typ, name, content string) error {
	recs, err := c.find(ctx, typ, name, content)
	if err != nil {
		return err
	}
	for _, r := range recs {
		if _, err := c.do(ctx, http.MethodDelete, c.recordsPath()+"/"+url.PathEscape(r.ID), nil); err != nil {
			return err
		}
	}
	return nil
}
