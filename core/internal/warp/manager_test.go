package warp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeProcess struct {
	startErr error
	killErr  error
	waiting  chan struct{}
	exited   chan struct{}
	once     sync.Once
}

func (p *fakeProcess) Start() error {
	if p.startErr != nil {
		return p.startErr
	}
	close(p.waiting)
	return nil
}
func (p *fakeProcess) Wait() error {
	<-p.exited
	return nil
}
func (p *fakeProcess) Kill() error {
	p.once.Do(func() { close(p.exited) })
	return p.killErr
}

func testManager(t *testing.T, probe func(context.Context, string) error) (*Manager, *fakeProcess, func() []string, func() []string) {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "aether")
	if err := os.WriteFile(binary, []byte("test executable placeholder"), 0700); err != nil {
		t.Fatal(err)
	}
	child := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	var args, env []string
	manager := New(binary, filepath.Join(dir, "private"))
	manager.startProcess = func(_ string, gotArgs, gotEnv []string) process {
		args = append([]string(nil), gotArgs...)
		env = append([]string(nil), gotEnv...)
		return child
	}
	manager.probe = probe
	return manager, child, func() []string { return args }, func() []string { return env }
}

func TestStartWaitsForSOCKSReadinessAndStopReapsChild(t *testing.T) {
	manager, child, _, _ := testManager(t, func(context.Context, string) error { return nil })
	endpoint, err := manager.Start(context.Background(), Options{StartupTimeout: time.Second})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !strings.HasPrefix(endpoint, "127.0.0.1:") || manager.Endpoint() != endpoint || !manager.Running() {
		t.Fatalf("unexpected running state endpoint=%q", endpoint)
	}
	if err := manager.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if manager.Running() || manager.Endpoint() != "" {
		t.Fatal("manager should be stopped after Stop")
	}
	select {
	case <-child.exited:
	default:
		t.Fatal("child process was not killed")
	}
}

func TestStartUsesHTTP2AndEnvironmentForConfiguredUpstream(t *testing.T) {
	manager, _, args, env := testManager(t, func(context.Context, string) error { return nil })
	upstream := "socks5://user:secret@127.0.0.1:1080"
	_, err := manager.Start(context.Background(), Options{UpstreamURL: upstream})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer manager.Stop()
	joinedArgs := strings.Join(args(), " ")
	if strings.Contains(joinedArgs, "secret") || !strings.Contains(joinedArgs, "--h2") || strings.Contains(joinedArgs, "--h3") || !strings.Contains(joinedArgs, "--dual") {
		t.Fatalf("unexpected command arguments: %q", joinedArgs)
	}
	found := false
	for _, item := range env() {
		if item == "AETHER_UPSTREAM="+upstream {
			found = true
		}
	}
	if !found {
		t.Fatal("expected upstream URL in AETHER_UPSTREAM environment")
	}
}

func TestStartRejectsInvalidUpstreamBeforeStartingChild(t *testing.T) {
	manager, child, _, _ := testManager(t, func(context.Context, string) error { return nil })
	_, err := manager.Start(context.Background(), Options{UpstreamURL: "file:///tmp/secret"})
	if err == nil {
		t.Fatal("expected invalid upstream error")
	}
	select {
	case <-child.waiting:
		t.Fatal("child must not start for invalid upstream")
	default:
	}
}

func TestStartStopsChildWhenReadinessTimesOut(t *testing.T) {
	manager, child, _, _ := testManager(t, func(context.Context, string) error {
		return errors.New("not ready")
	})
	_, err := manager.Start(context.Background(), Options{StartupTimeout: 20 * time.Millisecond})
	if err == nil {
		t.Fatal("expected startup timeout")
	}
	if manager.Running() {
		t.Fatal("child should be stopped after startup timeout")
	}
	select {
	case <-child.exited:
	default:
		t.Fatal("child process should be killed after startup timeout")
	}
}

func TestStopHandlesChildExitingDuringKill(t *testing.T) {
	manager, child, _, _ := testManager(t, func(context.Context, string) error { return nil })
	if _, err := manager.Start(context.Background(), Options{StartupTimeout: time.Second}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Model the OS reporting that the process has already exited while
	// Wait completes concurrently with Stop.
	child.killErr = errors.New("process already exited")
	if err := manager.Stop(); err != nil {
		t.Fatalf("Stop should accept an already-exited child: %v", err)
	}
	if manager.Running() {
		t.Fatal("manager should not retain an exited child")
	}
}
