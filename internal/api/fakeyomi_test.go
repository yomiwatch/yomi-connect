package api_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect-sdk-go/protocol"
)

// fakeYomi stands in for Yomi servers on their public address: a TLS server
// with certificates from its own CA for whatever name the client asks
// (SNI), and the proof route signing with the key registered for the id in
// the Host name. Its mode makes it misbehave.
type fakeYomi struct {
	srv   *httptest.Server
	roots *x509.CertPool
	ca    *x509.Certificate
	caKey *ecdsa.PrivateKey

	mu     sync.Mutex
	keys   map[string]ed25519.PrivateKey
	hosts  map[string]string // custom URL host -> server id
	certs  map[string]*tls.Certificate
	mode   string   // "", "wrong_cert", "no_proof" (404), "bad_sig", "garbage", "huge_header"
	proofs []string // Host + nonce of each proof request
}

func newFakeYomi(t *testing.T) *fakeYomi {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake yomi CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(der)
	f := &fakeYomi{roots: x509.NewCertPool(), ca: ca, caKey: caKey,
		keys: map[string]ed25519.PrivateKey{}, hosts: map[string]string{}, certs: map[string]*tls.Certificate{}}
	f.roots.AddCert(ca)
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.TLS = &tls.Config{GetCertificate: f.certificate}
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0) // refused handshakes are the point of some tests
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeYomi) addr() string { return f.srv.Listener.Addr().String() }

func (f *fakeYomi) add(id string, priv ed25519.PrivateKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[id] = priv
}

// addHost makes the proof route answer for server id on host (a custom
// URL's host, as behind the owner's reverse proxy).
func (f *fakeYomi) addHost(host, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hosts[host] = id
}

func (f *fakeYomi) setMode(m string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = m
}

func (f *fakeYomi) proofCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.proofs)
}

func (f *fakeYomi) certificate(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := h.ServerName
	if f.mode == "wrong_cert" {
		name = "other.yomi.direct"
	}
	if c, ok := f.certs[name]; ok {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, f.ca, &key.PublicKey, f.caKey)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	f.certs[name] = c
	return c, nil
}

func (f *fakeYomi) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || r.URL.Path != protocol.ProofPath {
		http.NotFound(w, r)
		return
	}
	nonce := r.URL.Query().Get("nonce")
	f.mu.Lock()
	f.proofs = append(f.proofs, r.Host+" "+nonce)
	mode := f.mode
	id, _, _ := strings.Cut(r.Host, ".")
	if h, ok := f.hosts[strings.ToLower(hostOnly(r.Host))]; ok {
		id = h
	}
	priv := f.keys[id]
	f.mu.Unlock()
	switch {
	case mode == "no_proof" || priv == nil:
		http.NotFound(w, r)
		return
	case mode == "garbage":
		w.Write([]byte("<html>not json</html>"))
		return
	case mode == "bad_sig":
		_, priv, _ = ed25519.GenerateKey(rand.Reader)
	}
	sig, err := protocol.SignProof(priv, id, nonce)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if mode == "huge_header" {
		// A valid proof behind a 1 MB header line.
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		body, _ := json.Marshal(protocol.ProofResponse{Signature: sig})
		fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nX-Pad: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
			strings.Repeat("a", 1<<20), len(body), body)
		buf.Flush()
		return
	}
	json.NewEncoder(w).Encode(protocol.ProofResponse{Signature: sig})
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}
