// Package client is de Go-client voor Yomi Connect, bedoeld voor yomi-server.
//
// Alle verzoeken behalve Register worden ondertekend met de Ed25519-sleutel
// van de server. Een Client is veilig voor gelijktijdig gebruik zolang ID en
// Now niet worden gewijzigd terwijl er verzoeken lopen.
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
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/flowan/yomi-connect/protocol"
)

// Error is een foutantwoord van de dienst.
type Error struct {
	Status int    // HTTP-status
	Fout   string // Nederlandse foutmelding van de dienst
}

func (e *Error) Error() string {
	return fmt.Sprintf("yomi connect: %d: %s", e.Status, e.Fout)
}

// Client praat met Yomi Connect namens één thuisserver.
type Client struct {
	// ID is het server-id; leeg vóór registratie. Register vult het in.
	// Bewaar het samen met de privésleutel.
	ID string
	// Now levert de tijd voor handtekeningen; standaard time.Now.
	Now func() time.Time

	base string
	priv ed25519.PrivateKey
	http *http.Client
}

// New maakt een Client. id is "" vóór registratie.
func New(baseURL string, priv ed25519.PrivateKey, id string) *Client {
	return &Client{
		ID:   id,
		Now:  time.Now,
		base: strings.TrimRight(baseURL, "/"),
		priv: priv,
		http: &http.Client{Timeout: 10 * time.Second},
	}
}

// Register registreert de publieke sleutel en zet c.ID.
func (c *Client) Register(ctx context.Context) (protocol.RegisterResponse, error) {
	pub, ok := c.priv.Public().(ed25519.PublicKey)
	if !ok {
		return protocol.RegisterResponse{}, errors.New("yomi connect: ongeldige sleutel")
	}
	var res protocol.RegisterResponse
	req := protocol.RegisterRequest{PublicKey: base64.RawURLEncoding.EncodeToString(pub)}
	if err := c.do(ctx, http.MethodPost, "/v1/servers", req, false, &res); err != nil {
		return protocol.RegisterResponse{}, err
	}
	c.ID = res.ID
	return res, nil
}

// SetAddress stelt het LAN-adres in; de dienst zet het A-record <id>.<zone>.
func (c *Client) SetAddress(ctx context.Context, lanIP string, port int) error {
	return c.serverCall(ctx, http.MethodPut, "address", protocol.AddressRequest{LANIP: lanIP, Port: port})
}

// SetCustomURL stelt een eigen https-adres in in plaats van een LAN-adres.
func (c *Client) SetCustomURL(ctx context.Context, url string) error {
	return c.serverCall(ctx, http.MethodPut, "address", protocol.AddressRequest{CustomURL: url})
}

// SetChallenge zet een ACME DNS-01 TXT-waarde op _acme-challenge.<id>.<zone>.
func (c *Client) SetChallenge(ctx context.Context, value string) error {
	return c.serverCall(ctx, http.MethodPut, "acme-challenge", protocol.ChallengeRequest{Value: value})
}

// ClearChallenge verwijdert een eerder gezette ACME TXT-waarde.
func (c *Client) ClearChallenge(ctx context.Context, value string) error {
	return c.serverCall(ctx, http.MethodDelete, "acme-challenge", protocol.ChallengeRequest{Value: value})
}

// ClaimPairing koppelt een op de tv getoonde code aan deze server.
// Hoofdletters en spaties maken niet uit. Fouten (*Error) hebben status 404
// (onbekende code), 409 (al gebruikt), 410 (verlopen), 412 (eerst een adres
// instellen) of 429 (te veel pogingen).
func (c *Client) ClaimPairing(ctx context.Context, code string) error {
	return c.do(ctx, http.MethodPost, "/v1/pair/claim", protocol.ClaimRequest{Code: code}, true, nil)
}

// Config haalt de configuratie voor servers op.
func (c *Client) Config(ctx context.Context) (protocol.ConfigResponse, error) {
	var res protocol.ConfigResponse
	if err := c.do(ctx, http.MethodGet, "/v1/config", nil, true, &res); err != nil {
		return protocol.ConfigResponse{}, err
	}
	return res, nil
}

func (c *Client) serverCall(ctx context.Context, method, what string, body any) error {
	if c.ID == "" {
		return errors.New("yomi connect: nog niet geregistreerd")
	}
	return c.do(ctx, method, "/v1/servers/"+url.PathEscape(c.ID)+"/"+what, body, true, nil)
}

const maxResponse = 1 << 20

func (c *Client) do(ctx context.Context, method, path string, in any, signed bool, out any) error {
	if signed && c.ID == "" {
		return errors.New("yomi connect: nog niet geregistreerd")
	}
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if signed {
		now := time.Now
		if c.Now != nil {
			now = c.Now
		}
		// Teken precies het pad dat wordt aangevraagd (inclusief een eventueel
		// pad in baseURL); de dienst verifieert met r.URL.Path.
		req.Header.Set("Authorization", protocol.SignRequest(c.priv, c.ID, method, req.URL.Path, now(), body))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var er protocol.ErrorResponse
		if json.Unmarshal(data, &er) != nil || er.Fout == "" {
			er.Fout = http.StatusText(resp.StatusCode)
		}
		return &Error{Status: resp.StatusCode, Fout: er.Fout}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("yomi connect: ongeldig antwoord: %w", err)
		}
	}
	return nil
}
