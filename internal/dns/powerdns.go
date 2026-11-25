package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// recordTTL is the TTL of the A and TXT records Yomi Connect manages.
const recordTTL = 60

// PowerDNS is a Provider backed by the HTTP API of PowerDNS Authoritative.
// The zone must already exist; with SOA-EDIT-API set on the zone, every
// change bumps the SOA serial so secondaries are notified.
type PowerDNS struct {
	// Logger receives warnings that do not fail the call (a failed
	// NOTIFY); nil means slog.Default().
	Logger *slog.Logger

	baseURL, apiKey, serverID, zone string
	client                          *http.Client
	// mu serialises every rrset change (the read-modify-write of TXT
	// rrsets in particular), so concurrent challenges for the same name
	// cannot lose each other's values.
	mu sync.Mutex
}

// NewPowerDNS creates a PowerDNS provider. baseURL is the API's base, e.g.
// http://127.0.0.1:8081; serverID is usually "localhost"; zone is the zone
// name with or without the trailing dot.
func NewPowerDNS(baseURL, apiKey, serverID, zone string) *PowerDNS {
	return &PowerDNS{
		baseURL:  strings.TrimRight(baseURL, "/"),
		apiKey:   apiKey,
		serverID: serverID,
		zone:     fqdn(zone),
		client: &http.Client{
			Timeout: 10 * time.Second,
			// Never follow redirects: that would send X-API-Key elsewhere.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirects are not followed")
			},
		},
	}
}

// fqdn returns name with exactly one trailing dot.
func fqdn(name string) string { return strings.TrimRight(name, ".") + "." }

type pdnsRec struct {
	Content  string `json:"content"`
	Disabled bool   `json:"disabled"`
}

type pdnsSet struct {
	Name       string    `json:"name"`
	Type       string    `json:"type"`
	TTL        int       `json:"ttl,omitempty"`
	ChangeType string    `json:"changetype,omitempty"`
	Records    []pdnsRec `json:"records,omitempty"`
}

func (p *PowerDNS) zonePath() string {
	return "/api/v1/servers/" + url.PathEscape(p.serverID) + "/zones/" + url.PathEscape(p.zone)
}

func (p *PowerDNS) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-Key", p.apiKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("powerdns: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("powerdns: %w", err)
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		msg := ""
		if json.Unmarshal(raw, &e) == nil {
			msg = e.Error
		}
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
			if len(msg) > 200 {
				msg = msg[:200]
			}
		}
		return nil, fmt.Errorf("powerdns: %s %s: status %d: %s", method, path, resp.StatusCode, msg)
	}
	return raw, nil
}

func (p *PowerDNS) patch(ctx context.Context, set pdnsSet) error {
	_, err := p.do(ctx, http.MethodPatch, p.zonePath(), map[string]any{"rrsets": []pdnsSet{set}})
	return err
}

func (p *PowerDNS) replace(ctx context.Context, name, typ string, contents []string) error {
	set := pdnsSet{Name: name, Type: typ, TTL: recordTTL, ChangeType: "REPLACE"}
	for _, c := range contents {
		set.Records = append(set.Records, pdnsRec{Content: c})
	}
	return p.patch(ctx, set)
}

// records returns the contents of the rrset name/typ (nil when absent).
func (p *PowerDNS) records(ctx context.Context, name, typ string) ([]string, error) {
	q := url.Values{"rrset_name": {name}, "rrset_type": {typ}}
	raw, err := p.do(ctx, http.MethodGet, p.zonePath()+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var zone struct {
		RRSets []pdnsSet `json:"rrsets"`
	}
	if err := json.Unmarshal(raw, &zone); err != nil {
		return nil, fmt.Errorf("powerdns: invalid response: %w", err)
	}
	// Filter here as well: PowerDNS versions without rrset filtering return
	// the whole zone.
	var out []string
	for _, s := range zone.RRSets {
		if strings.EqualFold(s.Name, name) && s.Type == typ {
			for _, r := range s.Records {
				out = append(out, r.Content)
			}
		}
	}
	return out, nil
}

// notify asks PowerDNS to send a NOTIFY to the zone's secondaries right
// away, so ACME challenges reach them within seconds. A failure is logged,
// not returned: the change itself succeeded, and secondaries still catch up
// via the SOA refresh.
func (p *PowerDNS) notify(ctx context.Context) {
	if _, err := p.do(ctx, http.MethodPut, p.zonePath()+"/notify", nil); err != nil {
		log := p.Logger
		if log == nil {
			log = slog.Default()
		}
		log.Warn("powerdns notify failed", "zone", p.zone, "error", err.Error())
	}
}

func (p *PowerDNS) SetA(ctx context.Context, name, ip string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.replace(ctx, fqdn(name), "A", []string{ip})
}

// DeleteA deletes the A rrset, if any. It looks first, so removing a name
// that has none does not change the zone (and its serial).
func (p *PowerDNS) DeleteA(ctx context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	name = fqdn(name)
	recs, err := p.records(ctx, name, "A")
	if err != nil || len(recs) == 0 {
		return err
	}
	return p.patch(ctx, pdnsSet{Name: name, Type: "A", ChangeType: "DELETE"})
}

// ClearTXT deletes the whole TXT rrset (if any) and notifies secondaries.
func (p *PowerDNS) ClearTXT(ctx context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	name = fqdn(name)
	recs, err := p.records(ctx, name, "TXT")
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		return nil
	}
	if err := p.patch(ctx, pdnsSet{Name: name, Type: "TXT", ChangeType: "DELETE"}); err != nil {
		return err
	}
	p.notify(ctx)
	return nil
}

// quoteTXT renders value as one quoted TXT character-string.
func quoteTXT(value string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(value); i++ {
		if c := value[i]; c == '"' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(value[i])
	}
	b.WriteByte('"')
	return b.String()
}

// unquoteTXT turns PowerDNS TXT content (one or more quoted
// character-strings, with backslash escapes) into the joined value.
// Unquoted input is returned as it is.
func unquoteTXT(content string) string {
	if !strings.HasPrefix(content, `"`) {
		return content
	}
	var b strings.Builder
	in := false
	for i := 0; i < len(content); i++ {
		c := content[i]
		switch {
		case !in:
			if c == '"' {
				in = true
			}
		case c == '\\' && i+1 < len(content):
			i++
			if d, ok := decimalEscape(content[i:]); ok {
				b.WriteByte(d)
				i += 2
			} else {
				b.WriteByte(content[i])
			}
		case c == '"':
			in = false
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// decimalEscape parses the DDD of a \DDD escape at the start of s: exactly
// three decimal digits with a value of at most 255.
func decimalEscape(s string) (byte, bool) {
	if len(s) < 3 {
		return 0, false
	}
	d := 0
	for i := 0; i < 3; i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
		d = d*10 + int(s[i]-'0')
	}
	if d > 255 {
		return 0, false
	}
	return byte(d), true
}

func (p *PowerDNS) SetTXT(ctx context.Context, name, value string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	name = fqdn(name)
	recs, err := p.records(ctx, name, "TXT")
	if err != nil {
		return err
	}
	for _, r := range recs {
		if unquoteTXT(r) == value {
			return nil
		}
	}
	if len(recs) >= MaxTXT {
		return ErrTooManyTXT
	}
	if err := p.replace(ctx, name, "TXT", append(recs, quoteTXT(value))); err != nil {
		return err
	}
	p.notify(ctx)
	return nil
}

func (p *PowerDNS) DeleteTXT(ctx context.Context, name, value string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	name = fqdn(name)
	recs, err := p.records(ctx, name, "TXT")
	if err != nil {
		return err
	}
	keep := make([]string, 0, len(recs))
	for _, r := range recs {
		if unquoteTXT(r) != value {
			keep = append(keep, r)
		}
	}
	if len(keep) == len(recs) {
		return nil
	}
	if len(keep) == 0 {
		err = p.patch(ctx, pdnsSet{Name: name, Type: "TXT", ChangeType: "DELETE"})
	} else {
		err = p.replace(ctx, name, "TXT", keep)
	}
	if err != nil {
		return err
	}
	p.notify(ctx)
	return nil
}
