package proxy

import (
	"errors"
	"net"
	"testing"
	"time"
)

func TestRepeatedFailuresCollapseAndSettle(t *testing.T) {
	var r repeatedFailures
	if log, held := r.note("timeout"); !log || held != 0 {
		t.Fatalf("first: log=%v held=%d", log, held)
	}
	for i := 0; i < 149; i++ {
		if log, _ := r.note("timeout"); log {
			t.Fatalf("repeat %d was logged", i+1)
		}
	}
	if log, held := r.note("connection refused"); !log || held != 149 {
		t.Fatalf("new reason: log=%v held=%d", log, held)
	}
	if _, held := r.settled(); held != 0 {
		t.Fatalf("settled unexpectedly held %d", held)
	}
}

func TestRepeatedFailuresSpeakAgainAfterWindow(t *testing.T) {
	var r repeatedFailures
	r.note("timeout")
	r.note("timeout")
	r.note("timeout")
	r.mu.Lock()
	r.at = time.Now().Add(-repeatWindow - time.Second)
	r.mu.Unlock()
	if log, held := r.note("timeout"); !log || held != 2 {
		t.Fatalf("after window: log=%v held=%d", log, held)
	}
}

func TestRepeatedFailuresSettleOnRecovery(t *testing.T) {
	var r repeatedFailures
	r.note("timeout")
	for i := 0; i < 5; i++ {
		r.note("timeout")
	}
	if reason, held := r.settled(); reason != "timeout" || held != 5 {
		t.Fatalf("settled: %q %d", reason, held)
	}
	if _, held := r.settled(); held != 0 {
		t.Fatalf("settled twice: %d", held)
	}
}

func TestConnectionLimitRefusalsAreCollapsed(t *testing.T) {
	s := NewSOCKSServer(nil, time.Second, time.Second, 1)
	if !s.acquireConnSlot() {
		t.Fatal("first slot must be free")
	}
	for i := 0; i < 150; i++ {
		client, server := net.Pipe()
		_ = client.Close()
		s.handleConn(server)
	}
	s.rejections.mu.Lock()
	held := s.rejections.held
	s.rejections.mu.Unlock()
	if held != 149 {
		t.Fatalf("held %d refusals, want 149", held)
	}
	s.releaseConnSlot()
	// The accepted client must not settle a burst while refusals are recent.
	s.rejections.mu.Lock()
	s.rejections.last = time.Now().Add(-rejectionQuiet - time.Second)
	s.rejections.mu.Unlock()
	client, server := net.Pipe()
	_ = client.Close()
	s.handleConn(server)
	if reason, held := s.rejections.settled(); reason != "" || held != 0 {
		t.Fatalf("accepted client did not settle refusals: %q %d", reason, held)
	}
}

func TestNotConnectedMarksAlreadyReportedWakeFailure(t *testing.T) {
	cause := errors.New("Mozilla wake failed")
	marked := NotConnected(cause)
	if !isNotConnected(marked) {
		t.Fatal("wake failure was not marked as already reported")
	}
	if !errors.Is(marked, cause) {
		t.Fatal("marking the error must preserve its cause")
	}
	if NotConnected(nil) != nil {
		t.Fatal("nil error must remain nil")
	}
}

func TestRepeatedFailuresSettleOnlyAfterQuiet(t *testing.T) {
	var r repeatedFailures
	r.note("timeout")
	for range 5 {
		r.note("timeout")
	}
	if _, held := r.settledQuiet(time.Minute); held != 0 {
		t.Fatal("a recent failure burst was settled too early")
	}
	r.mu.Lock()
	r.last = time.Now().Add(-time.Minute - time.Second)
	r.mu.Unlock()
	if reason, held := r.settledQuiet(time.Minute); reason != "timeout" || held != 5 {
		t.Fatalf("after quiet spell: %q %d, want timeout and 5", reason, held)
	}
}
