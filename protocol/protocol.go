// Package protocol bevat de gedeelde typen en de ondertekening van Yomi Connect.
package protocol

import "time"

// RegisterRequest registreert een server met zijn publieke Ed25519-sleutel (base64url).
type RegisterRequest struct {
	PublicKey string `json:"publicKey"`
}

// RegisterResponse bevat het toegekende id en de bijbehorende hostnaam.
type RegisterResponse struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname"`
}

// AddressRequest stelt het adres in: óf LANIP+Port óf CustomURL.
type AddressRequest struct {
	LANIP     string `json:"lanIP,omitempty"`
	Port      int    `json:"port,omitempty"`
	CustomURL string `json:"customURL,omitempty"`
}

// ChallengeRequest zet een ACME DNS-01 challengewaarde.
type ChallengeRequest struct {
	Value string `json:"value"`
}

// PairStartResponse is het antwoord op het starten van een koppeling.
type PairStartResponse struct {
	Code      string    `json:"code"`
	PollToken string    `json:"pollToken"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// PairPollResponse is het antwoord op pollen; ServerURL is gevuld zodra gekoppeld.
type PairPollResponse struct {
	ServerURL string `json:"serverURL"`
}

// ClaimRequest claimt een koppelcode.
type ClaimRequest struct {
	Code string `json:"code"`
}

// ConfigResponse bevat de configuratie voor servers.
type ConfigResponse struct {
	TMDBKey string `json:"tmdbKey"`
}

// ErrorResponse is de JSON-foutvorm.
type ErrorResponse struct {
	Fout string `json:"fout"`
}
