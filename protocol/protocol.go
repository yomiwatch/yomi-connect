// Package protocol contains the shared types and request signing of Yomi Connect.
package protocol

import "time"

// RegisterRequest registers a server with its public Ed25519 key (base64url).
type RegisterRequest struct {
	PublicKey string `json:"publicKey"`
}

// RegisterResponse contains the assigned id and the matching hostname.
type RegisterResponse struct {
	ID       string `json:"id"`
	Hostname string `json:"hostname"`
}

// AddressRequest sets the address: either LANIP+Port or CustomURL.
//
// With LANIP+Port, PublicPort > 0 turns internet access on: <id>.<zone>
// then points at the public IPv4 address Connect sees the request come
// from (send it over IPv4), and the server is reachable on PublicPort
// there. PublicPort 0 points <id>.<zone> back at the LAN IP.
// lan.<id>.<zone> always points at the LAN IP. PublicPort is not allowed
// with CustomURL.
type AddressRequest struct {
	LANIP      string `json:"lanIP,omitempty"`
	Port       int    `json:"port,omitempty"`
	CustomURL  string `json:"customURL,omitempty"`
	PublicPort int    `json:"publicPort,omitempty"`
}

// AddressResponse is the response to a LAN address update (a custom URL is
// answered with 204). PublicIP is the public IPv4 address <id>.<zone> now
// points at, empty when internet access is off or not verified yet.
// PublicCheck is set when internet access was asked for (publicPort): one
// of the PublicCheck* values, PublicCheckOK when Connect verified that the
// public endpoint is this Yomi server (and PublicIP is set). Until then
// <id>.<zone> points at the LAN IP. Older versions of Yomi Connect answered
// 204 without a body, or published the public address without a check and
// without PublicCheck.
type AddressResponse struct {
	Hostname    string `json:"hostname"`
	LANHostname string `json:"lanHostname,omitempty"`
	PublicIP    string `json:"publicIP,omitempty"`
	PublicCheck string `json:"publicCheck,omitempty"`
}

// Results of verifying the public endpoint (AddressResponse.PublicCheck).
// Connect connects to the request's public IPv4 source on publicPort,
// requires a certificate valid for <id>.<zone> and asks ProofPath for a
// signature with the server's registered key.
const (
	// PublicCheckOK: verified; <id>.<zone> points at the public address.
	PublicCheckOK = "ok"
	// PublicCheckRefused: the connection was refused (the port is closed).
	PublicCheckRefused = ReachRefused
	// PublicCheckTimeout: nothing answered in time (a filtered port, a
	// line without its own public IPv4 address, or a VPN exit).
	PublicCheckTimeout = ReachTimeout
	// PublicCheckNoTLS: something answered but no TLS handshake followed.
	PublicCheckNoTLS = ReachNoTLS
	// PublicCheckWrongCertificate: the certificate that answered is not a
	// valid certificate for <id>.<zone>.
	PublicCheckWrongCertificate = "wrong_certificate"
	// PublicCheckNoProof: the endpoint did not prove it is this server (no
	// proof route, an older server, or a wrong signature).
	PublicCheckNoProof = "no_proof"
	// PublicCheckRateLimited: too many checks; Connect checks again on a
	// later update.
	PublicCheckRateLimited = "rate_limited"
)

// ChallengeRequest sets an ACME DNS-01 challenge value.
type ChallengeRequest struct {
	Value string `json:"value"`
}

// PairStartRequest is the optional body of starting a pairing. SecretHash is
// base64url (no padding) of SHA-256 of a secret only the TV knows; Connect
// passes it to the claiming server, which then requires the secret when the
// TV exchanges the code. Empty: the code is not bound (older TVs).
type PairStartRequest struct {
	SecretHash string `json:"secretHash,omitempty"`
}

// PairStartResponse is the response to starting a pairing.
type PairStartResponse struct {
	Code      string    `json:"code"`
	PollToken string    `json:"pollToken"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// PairPollResponse is the response to polling, once paired. ServerURL is
// the server's address (the public address while internet access is on).
// LANURL is https://lan.<id>.<zone>:<port>, which always points at the LAN
// IP; a TV tries it first. It is empty for a custom URL and from older
// versions of Yomi Connect.
type PairPollResponse struct {
	ServerURL string `json:"serverURL"`
	LANURL    string `json:"lanURL,omitempty"`
}

// ReachabilityRequest asks Connect to connect back to the server: to the
// public IPv4 address the request comes from (send it over IPv4), on Port.
type ReachabilityRequest struct {
	Port int `json:"port"`
}

// ReachabilityResponse is the result of connecting back. IP is the address
// Connect dialed (the request's source). Result is one of the Reach*
// constants. With ReachOK, Fingerprint is the lowercase hex SHA-256 of the
// leaf certificate (DER) that answered; the server compares it with its own.
type ReachabilityResponse struct {
	IP          string `json:"ip"`
	Result      string `json:"result"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// ReachabilityTimeout is the longest Connect spends on one reachability
// check (dial and TLS handshake). A client must wait clearly longer for the
// answer, or a slow result (a port that accepts but never speaks TLS) is
// lost while still counting against the server's hourly checks.
const ReachabilityTimeout = 8 * time.Second

// Reachability results.
const (
	// ReachOK: a TLS handshake succeeded (see Fingerprint).
	ReachOK = "ok"
	// ReachRefused: the connection was refused (the port is closed).
	ReachRefused = "refused"
	// ReachTimeout: nothing answered in time (a filtered port, or a line
	// without its own public IPv4 address).
	ReachTimeout = "timeout"
	// ReachNoTLS: something accepted the connection but did not complete a
	// TLS handshake.
	ReachNoTLS = "no_tls"
)

// ClaimRequest claims a pairing code.
type ClaimRequest struct {
	Code string `json:"code"`
}

// ClaimResponse is the response to claiming a code: the SecretHash the TV
// sent when it started the pairing, or empty.
type ClaimResponse struct {
	SecretHash string `json:"secretHash,omitempty"`
}

// ConfigResponse contains the configuration for servers.
type ConfigResponse struct {
	TMDBKey string `json:"tmdbKey"`
}

// ErrorResponse is the JSON error shape. Message is an English description
// for logs and developers; clients should translate Code (one of the Code*
// constants) for display.
type ErrorResponse struct {
	Message string `json:"error"`
	Code    string `json:"code"`
}

// Error codes returned in ErrorResponse.Code. They are stable: clients may
// rely on them to show a translated message.
const (
	// CodeNotFound (404): unknown route.
	CodeNotFound = "not_found"
	// CodeMethodNotAllowed (405): the route does not support this method.
	CodeMethodNotAllowed = "method_not_allowed"
	// CodeRateLimited (429): too many requests; see the Retry-After header.
	CodeRateLimited = "rate_limited"
	// CodeInvalidJSON (400): the request body is not valid JSON.
	CodeInvalidJSON = "invalid_json"
	// CodeRequestTooLarge (413): the request body exceeds 64 KB.
	CodeRequestTooLarge = "request_too_large"
	// CodeUnreadableRequest (400): the request body could not be read.
	CodeUnreadableRequest = "unreadable_request"
	// CodeInternal (500): internal error.
	CodeInternal = "internal_error"
	// CodeIDAllocationFailed (500): no free server id could be assigned.
	CodeIDAllocationFailed = "id_allocation_failed"
	// CodeInvalidSignature (401): missing, malformed or invalid signature,
	// unknown server id or clock skew too large.
	CodeInvalidSignature = "invalid_signature"
	// CodeForbidden (403): the signed server id does not match the {id} in the path.
	CodeForbidden = "forbidden"
	// CodeInvalidPublicKey (400): the public key is not a base64url Ed25519
	// key, or it is a small-order (weak) point.
	CodeInvalidPublicKey = "invalid_public_key"
	// CodePublicKeyTaken (409): a server with this public key is already
	// registered; generate a new key pair to register again.
	CodePublicKeyTaken = "public_key_taken"
	// CodeInvalidAddressRequest (400): neither or both of LAN address and
	// custom URL given, or a public port without a LAN address.
	CodeInvalidAddressRequest = "invalid_address_request"
	// CodeInvalidCustomURL (400): the custom URL is not acceptable (see NormalizeCustomURL).
	CodeInvalidCustomURL = "invalid_custom_url"
	// CodeInvalidLANIP (400): the LAN IP is not a private IPv4 address.
	CodeInvalidLANIP = "invalid_lan_ip"
	// CodeInvalidPort (400): the port is not between 1 and 65535, or the
	// public port is not 0 or between 1 and 65535, or the reachability
	// port is not between 1 and 65535.
	CodeInvalidPort = "invalid_port"
	// CodeNoPublicIP (400): internet access was asked for (publicPort), or a
	// reachability check, but the request did not come from a public IPv4
	// address (see PublicIPv4).
	CodeNoPublicIP = "no_public_ip"
	// CodeDNSFailed (502): the DNS provider could not set or delete the record.
	CodeDNSFailed = "dns_failed"
	// CodeInvalidChallenge (400): the ACME challenge value is not 1–255 base64url characters.
	CodeInvalidChallenge = "invalid_challenge"
	// CodeTooManyChallenges (409): the maximum number of ACME TXT values is already set.
	CodeTooManyChallenges = "too_many_challenges"
	// CodeInvalidSecretHash (400): the secretHash in the body of starting a
	// pairing is not base64url (no padding) of 32 bytes (see ValidSecretHash).
	CodeInvalidSecretHash = "invalid_secret_hash"
	// CodeTooManyPendingCodes (503): too many open pairing codes; try again later.
	CodeTooManyPendingCodes = "too_many_pending_codes"
	// CodePairingUnknown (404): unknown poll token (or already fetched and past its window).
	CodePairingUnknown = "pairing_unknown"
	// CodePairingCodeUnknown (404): unknown or malformed pairing code.
	CodePairingCodeUnknown = "pairing_code_unknown"
	// CodePairingCodeExpired (410): the pairing code has expired.
	CodePairingCodeExpired = "pairing_code_expired"
	// CodePairingCodeClaimed (409): the pairing code has already been used.
	CodePairingCodeClaimed = "pairing_code_claimed"
	// CodeNoAddress (412): the server has no address yet; set one first.
	CodeNoAddress = "no_address"
	// CodeServerBlocked (403): the operator of Yomi Connect blocked this
	// server (abuse); its names are removed and every signed request,
	// including pairing claims, is refused.
	CodeServerBlocked = "server_blocked"
	// CodeServerTooOld (426): this Yomi server's API level
	// (X-Yomi-Api-Level, see HeaderAPILevel) is below the minimum that
	// Yomi Connect supports; the server has to be updated.
	CodeServerTooOld = "server_too_old"
)

// HeaderAPILevel is the request header in which a Yomi server sends its API
// level (a positive integer, 1 and up). It is not part of the signed data.
// A missing or unparsable header counts as level 1.
const HeaderAPILevel = "X-Yomi-Api-Level"
