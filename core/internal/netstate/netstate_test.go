package netstate

import (
	"testing"
	"time"
)

func TestWaitForConnectionWakesOnReport(t *testing.T) {
	Report(false)
	defer Report(true)

	done := make(chan struct{})
	result := make(chan bool, 1)
	go func() { result <- WaitForConnection(done) }()

	select {
	case got := <-result:
		t.Fatalf("wait returned before network restoration: %t", got)
	case <-time.After(30 * time.Millisecond):
	}

	Report(true)
	select {
	case got := <-result:
		if !got {
			t.Fatal("wait stopped instead of observing network restoration")
		}
	case <-time.After(time.Second):
		t.Fatal("wait did not wake when the network was restored")
	}
}

func TestWaitForConnectionStopsWhenClosed(t *testing.T) {
	Report(false)
	defer Report(true)

	done := make(chan struct{})
	result := make(chan bool, 1)
	go func() { result <- WaitForConnection(done) }()
	close(done)

	select {
	case got := <-result:
		if got {
			t.Fatal("wait reported a network after shutdown")
		}
	case <-time.After(time.Second):
		t.Fatal("wait did not stop when closed")
	}
}
