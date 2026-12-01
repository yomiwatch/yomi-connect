// Package client is the Go client for Yomi Connect, intended for yomi-server.
//
// All requests except Register are signed with the server's Ed25519 key. A
// Client is safe for concurrent use as long as ID and Now are not changed
// while requests are in flight.
package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yomiwatch/yomi-connect/protocol"
)

// Error is an error response from the service.
type Error struct {
	Status  int    // HTTP status
	Code    string // machine-readable code (protocol.Code*); "" if the response had none
	Message string // English error message from the service
	// ClockOffset is how far this machine's clock (Client.Now) was ahead of
	// the service's when the response arrived: positive = ahead, negative =
	// behind, measured against the response's Date header (whole seconds).
	// Only meaningful when ClockKnown. Connect rejects signatures whose time
	// is more than protocol.MaxClockSkew off, with invalid_signature.
	ClockOffset time.Duration
	ClockKnown  bool // the response had a valid Date header
}

func (e *Error) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("yomi connect: %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("yomi connect: %d %s: %s", e.Status, e.Code, e.Message)
}

// IsServerTooOld reports whether err (or an error it wraps) is Connect's
// 426 server_too_old: this server's API level is below the minimum and
// the server needs an update.
func IsServerTooOld(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == protocol.CodeServerTooOld
}

// Client talks to Yomi Connect on behalf of one home server.
type Client struct {
	// ID is the server id; empty before registration. Register sets it.
	// Store it together with the private key.
	ID string
	// Now provides the time for signatures; time.Now by default.
	Now func() time.Time
	// APILevel is this server's API level, sent as X-Yomi-Api-Level on
	// every request (outside the signature). 0 sends no header, which
	// Connect counts as level 1. Connect answers 426 server_too_old
	// when the level is below its minimum; see IsServerTooOld.
	APILevel int

	base string
	err  error // set by New for an unacceptable baseURL; returned by every call
	priv ed25519.PrivateKey
	http *http.Client
	// reach4 only dials IPv4, for requests whose source address Connect
	// takes as the server's public IPv4 address and then connects back to
	// (CheckReachability, an address update with internet access), with a
	// timeout that outwaits Connect's check.
	reach4 *http.Client
}

// New creates a Client. id is "" before registration. baseURL must be an
// https URL; plain http is only accepted for localhost, 127.0.0.1 and [::1]
// (tests and local development). For any other URL the Client is unusable:
// every call returns an error.
func New(baseURL string, priv ed25519.PrivateKey, id string) *Client {
	t4 := ipv4Transport()
	return &Client{
		ID:     id,
		Now:    time.Now,
		base:   strings.TrimRight(baseURL, "/"),
		err:    checkBaseURL(baseURL),
		priv:   priv,
		http:   newHTTPClient(nil, requestTimeout),
		reach4: newHTTPClient(t4, reachWait),
	}
}

const (
	// requestTimeout bounds every call except CheckReachability.
	requestTimeout = 10 * time.Second
	// reachWait bounds CheckReachability and address updates with
	// internet access: Connect's own budget plus a
	// margin for the connection to Connect and the round trip.
	reachWait = protocol.ReachabilityTimeout + 7*time.Second
)

func newHTTPClient(t http.RoundTripper, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: t,
		Timeout:   timeout,
		// A redirect could move a signed request to plain http or to
		// another host; the service never redirects.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("yomi connect: redirects are not followed")
		},
	}
}

// ipv4Transport is the default transport, but dialing only over IPv4.
func ipv4Transport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	t.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
		return d.DialContext(ctx, "tcp4", addr)
	}
	return t
}

// Err reports whether the Client is usable: it returns the error every call
// would return because of an unacceptable base URL, or nil.
func (c *Client) Err() error { return c.err }

// checkBaseURL accepts https URLs, and http only for loopback hosts.
func checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("yomi connect: invalid base URL %q", raw)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
			return nil
		}
	}
	return fmt.Errorf("yomi connect: base URL must use https: %q", raw)
}

// Register registers the public key and sets c.ID.
func (c *Client) Register(ctx context.Context) (protocol.RegisterResponse, error) {
	pub, ok := c.priv.Public().(ed25519.PublicKey)
	if !ok {
		return protocol.RegisterResponse{}, errors.New("yomi connect: invalid key")
	}
	var res protocol.RegisterResponse
	req := protocol.RegisterRequest{PublicKey: base64.RawURLEncoding.EncodeToString(pub)}
	if err := c.do(ctx, http.MethodPost, "/v1/servers", req, false, &res); err != nil {
		return protocol.RegisterResponse{}, err
	}
	c.ID = res.ID
	return res, nil
}

// PutAddress sets the address. With a LAN address the service points
// lan.<id>.<zone> at the LAN IP, and <id>.<zone> at the LAN IP or, with
// req.PublicPort > 0, at the public IPv4 address the request comes from;
// such a request is therefore sent over IPv4 only. Connect only publishes
// that public address after checking that this server answers there (see
// protocol.ProofPath); the response's PublicCheck says how that went, and
// the call waits as long as CheckReachability. Errors (*Error) include 400
// protocol.CodeNoPublicIP when that source address is not public, and 403
// protocol.CodeServerBlocked.
//
// A custom URL, or an older service, answers without a body: the result is
// then the zero AddressResponse and nil.
func (c *Client) PutAddress(ctx context.Context, req protocol.AddressRequest) (protocol.AddressResponse, error) {
	if c.ID == "" {
		return protocol.AddressResponse{}, errors.New("yomi connect: not registered yet")
	}
	data, err := c.sendVia(ctx, c.addressClient(req), http.MethodPut, "/v1/servers/"+url.PathEscape(c.ID)+"/address", req, true)
	if err != nil {
		return protocol.AddressResponse{}, err
	}
	var res protocol.AddressResponse
	if len(bytes.TrimSpace(data)) == 0 { // 204 without a body
		return res, nil
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return protocol.AddressResponse{}, fmt.Errorf("yomi connect: invalid response: %w", err)
	}
	return res, nil
}

// addressClient is the HTTP client for an address update: with internet
// access IPv4 only (Connect takes the source as the public address), and
// as long as a reachability check, since Connect first checks the public
// address (protocol.AddressResponse.PublicCheck).
func (c *Client) addressClient(req protocol.AddressRequest) *http.Client {
	if req.PublicPort > 0 {
		return c.reach4
	}
	return c.http
}

// SetAddress sets the LAN address (internet access off); see PutAddress.
func (c *Client) SetAddress(ctx context.Context, lanIP string, port int) error {
	_, err := c.PutAddress(ctx, protocol.AddressRequest{LANIP: lanIP, Port: port})
	return err
}

// SetCustomURL sets a custom https URL instead of a LAN address.
func (c *Client) SetCustomURL(ctx context.Context, url string) error {
	_, err := c.PutAddress(ctx, protocol.AddressRequest{CustomURL: url})
	return err
}

// SetChallenge sets an ACME DNS-01 TXT value on _acme-challenge.<id>.<zone>.
func (c *Client) SetChallenge(ctx context.Context, value string) error {
	return c.serverCall(ctx, http.MethodPut, "acme-challenge", protocol.ChallengeRequest{Value: value})
}

// ClearChallenge removes a previously set ACME TXT value.
func (c *Client) ClearChallenge(ctx context.Context, value string) error {
	return c.serverCall(ctx, http.MethodDelete, "acme-challenge", protocol.ChallengeRequest{Value: value})
}

// ClaimPairing pairs a code shown on the TV with this server. Case and
// spaces do not matter. Errors (*Error) have status 404
// (protocol.CodePairingCodeUnknown), 409 (CodePairingCodeClaimed), 410
// (CodePairingCodeExpired), 412 (CodeNoAddress: set an address first) or 429
// (CodeRateLimited: too many attempts).
//
// On success it returns the SecretHash the TV sent when it started the
// pairing; empty if the TV did not bind the code (older TVs) or the service
// is an older version that answers without a body.
func (c *Client) ClaimPairing(ctx context.Context, code string) (protocol.ClaimResponse, error) {
	data, err := c.send(ctx, http.MethodPost, "/v1/pair/claim", protocol.ClaimRequest{Code: code}, true)
	if err != nil {
		return protocol.ClaimResponse{}, err
	}
	var res protocol.ClaimResponse
	if len(bytes.TrimSpace(data)) == 0 { // older service: 204 without a body
		return res, nil
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return protocol.ClaimResponse{}, fmt.Errorf("yomi connect: invalid response: %w", err)
	}
	return res, nil
}

// CheckReachability asks the service to connect back to this server on
// port, at the public IPv4 address the request comes from (so it is sent
// over IPv4 only), and to do a TLS handshake there. The result is one of the
// protocol.Reach* constants; with protocol.ReachOK, Fingerprint is the hex
// SHA-256 of the certificate that answered, to compare with our own. The
// call waits up to protocol.ReachabilityTimeout plus a margin (15 s), so
// Connect's answer arrives even when the check runs to its deadline.
// Errors (*Error) include 400 protocol.CodeNoPublicIP and
// protocol.CodeInvalidPort, 429 protocol.CodeRateLimited, and 404
// protocol.CodeNotFound from an older service without the check.
func (c *Client) CheckReachability(ctx context.Context, port int) (protocol.ReachabilityResponse, error) {
	if c.ID == "" {
		return protocol.ReachabilityResponse{}, errors.New("yomi connect: not registered yet")
	}
	data, err := c.sendVia(ctx, c.reach4, http.MethodPost, "/v1/servers/"+url.PathEscape(c.ID)+"/reachability", protocol.ReachabilityRequest{Port: port}, true)
	if err != nil {
		return protocol.ReachabilityResponse{}, err
	}
	var res protocol.ReachabilityResponse
	if err := json.Unmarshal(data, &res); err != nil {
		return protocol.ReachabilityResponse{}, fmt.Errorf("yomi connect: invalid response: %w", err)
	}
	return res, nil
}

// Config fetches the configuration for servers.
func (c *Client) Config(ctx context.Context) (protocol.ConfigResponse, error) {
	var res protocol.ConfigResponse
	if err := c.do(ctx, http.MethodGet, "/v1/config", nil, true, &res); err != nil {
		return protocol.ConfigResponse{}, err
	}
	return res, nil
}

func (c *Client) serverCall(ctx context.Context, method, what string, body any) error {
	if c.ID == "" {
		return errors.New("yomi connect: not registered yet")
	}
	return c.do(ctx, method, "/v1/servers/"+url.PathEscape(c.ID)+"/"+what, body, true, nil)
}

const maxResponse = 1 << 20

// do sends a request and decodes a successful response into out (if not nil).
func (c *Client) do(ctx context.Context, method, path string, in any, signed bool, out any) error {
	data, err := c.send(ctx, method, path, in, signed)
	if err != nil {
		return err
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("yomi connect: invalid response: %w", err)
		}
	}
	return nil
}

// send sends a request and returns the body of a successful (2xx) response;
// any other status becomes an *Error.
func (c *Client) send(ctx context.Context, method, path string, in any, signed bool) ([]byte, error) {
	return c.sendVia(ctx, c.http, method, path, in, signed)
}

// sendVia is send over hc.
func (c *Client) sendVia(ctx context.Context, hc *http.Client, method, path string, in any, signed bool) ([]byte, error) {
	if c.err != nil {
		return nil, c.err
	}
	if signed && c.ID == "" {
		return nil, errors.New("yomi connect: not registered yet")
	}
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.APILevel > 0 {
		req.Header.Set(protocol.HeaderAPILevel, strconv.Itoa(c.APILevel))
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	if signed {
		// Sign exactly the path being requested (including any path in
		// baseURL); the service verifies against r.URL.Path.
		req.Header.Set("Authorization", protocol.SignRequest(c.priv, c.ID, method, req.URL.Path, now(), body))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var er protocol.ErrorResponse
		if json.Unmarshal(data, &er) != nil {
			er = protocol.ErrorResponse{}
		}
		if er.Message == "" {
			er.Message = http.StatusText(resp.StatusCode)
		}
		e := &Error{Status: resp.StatusCode, Code: er.Code, Message: er.Message}
		if d, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
			// Date has whole seconds; compare at that precision.
			e.ClockOffset = now().Truncate(time.Second).Sub(d)
			e.ClockKnown = true
		}
		return nil, e
	}
	return data, nil
}
