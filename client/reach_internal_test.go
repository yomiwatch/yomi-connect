package client

import (
	"testing"
	"time"

	"github.com/yomiwatch/yomi-connect/protocol"
)

// CheckReachability must outwait Connect's own check, or slow results are
// lost while still counting against the hourly checks.
func TestReachWaitExceedsServerBudget(t *testing.T) {
	if reachWait < protocol.ReachabilityTimeout+5*time.Second {
		t.Fatalf("reachWait %v leaves too little margin over %v", reachWait, protocol.ReachabilityTimeout)
	}
	c := New("https://connect.example", nil, "x")
	if c.reach4.Timeout != reachWait || c.http.Timeout != requestTimeout {
		t.Fatalf("timeouts %v / %v", c.reach4.Timeout, c.http.Timeout)
	}
}

// An address update with internet access waits for Connect's check of the
// public address, which has the same budget as a reachability check.
func TestPublicAddressUpdateWaitsForCheck(t *testing.T) {
	c := New("https://connect.example", nil, "x")
	if hc := c.addressClient(protocol.AddressRequest{LANIP: "192.168.1.5", Port: 1, PublicPort: 1}); hc != c.reach4 {
		t.Fatal("public update does not use the IPv4 client with the check's timeout")
	}
	if hc := c.addressClient(protocol.AddressRequest{LANIP: "192.168.1.5", Port: 1}); hc != c.http {
		t.Fatal("LAN update does not use the default client")
	}
}
