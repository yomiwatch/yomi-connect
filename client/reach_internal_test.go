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
	if c.reach4.Timeout != reachWait || c.http4.Timeout != requestTimeout {
		t.Fatalf("timeouts %v / %v", c.reach4.Timeout, c.http4.Timeout)
	}
}
