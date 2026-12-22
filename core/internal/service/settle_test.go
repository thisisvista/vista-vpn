package service

import (
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

// A test that fails while the network settles runs again until it passes;
// once the network has settled, a failure stays.
func TestSettleTest(t *testing.T) {
	old := testSettleRetry
	testSettleRetry = time.Millisecond
	t.Cleanup(func() { testSettleRetry = old })
	failed := proxy.ConnectionTestResult{Error: "the test site did not answer"}
	passed := proxy.ConnectionTestResult{OK: true}

	runs := 0
	got := settleTest(failed, func() bool { return true }, func() (proxy.ConnectionTestResult, bool) {
		runs++
		if runs < 3 {
			return failed, true
		}
		return passed, true
	})
	if !got.OK || runs != 3 {
		t.Fatalf("while settling: ok=%t after %d runs", got.OK, runs)
	}

	runs = 0
	got = settleTest(failed, func() bool { return false }, func() (proxy.ConnectionTestResult, bool) {
		runs++
		return passed, true
	})
	if got.OK || runs != 0 {
		t.Fatalf("settled: ok=%t after %d runs", got.OK, runs)
	}

	settling := 2
	got = settleTest(failed, func() bool { settling--; return settling >= 0 }, func() (proxy.ConnectionTestResult, bool) {
		return failed, true
	})
	if got.OK {
		t.Fatal("a failure that outlasts the settling passed")
	}

	got = settleTest(failed, func() bool { return true }, func() (proxy.ConnectionTestResult, bool) {
		return proxy.ConnectionTestResult{}, false
	})
	if got.Error != failed.Error {
		t.Fatalf("given up: %+v", got)
	}
}

// A newer successful test stands against an older concurrent failure.
func TestPassStands(t *testing.T) {
	start := time.Now()
	pass := &proxy.ConnectionTestResult{OK: true, At: start}
	failed := proxy.ConnectionTestResult{At: start.Add(time.Second)}
	if !passStands(pass, start.Add(5*time.Second), failed) {
		t.Fatal("a failure during a pass replaced it")
	}
	if passStands(pass, start.Add(500*time.Millisecond), failed) {
		t.Fatal("a pass recorded before the failing test started stood")
	}
	if passStands(&proxy.ConnectionTestResult{At: start}, start.Add(5*time.Second), failed) {
		t.Fatal("a failure stood as a pass")
	}
	if passStands(nil, start.Add(5*time.Second), failed) {
		t.Fatal("no test stood")
	}
	if passStands(pass, start.Add(5*time.Second), proxy.ConnectionTestResult{OK: true, At: start.Add(time.Second)}) {
		t.Fatal("a pass was held back")
	}
}
