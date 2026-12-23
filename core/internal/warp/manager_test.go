package warp

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeProcess struct {
	startErr error
	killErr  error
	waiting  chan struct{}
	exited   chan struct{}
	once     sync.Once
	onStart  func()
}

func (p *fakeProcess) Start() error {
	if p.startErr != nil {
		return p.startErr
	}
	close(p.waiting)
	if p.onStart != nil {
		p.onStart()
	}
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
	child.onStart = func() { manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345") }
	manager.startProcess = func(_ string, gotArgs, gotEnv []string) process {
		args = append([]string(nil), gotArgs...)
		env = append([]string(nil), gotEnv...)
		return child
	}
	manager.probe = probe
	return manager, child, func() []string { return args }, func() []string { return env }
}

func TestValidateOptionsRejectsInvalidSNIHost(t *testing.T) {
	for _, sni := range []string{"chatgpt.com", "Chat.OpenAI.com", "a-b.example"} {
		if err := validateOptions(Options{SNI: sni}); err != nil {
			t.Errorf("valid SNI %q rejected: %v", sni, err)
		}
	}
	for _, sni := range []string{"chatgpt", "-a.com", "a-.com", "a..com", "a.com."} {
		if err := validateOptions(Options{SNI: sni}); err == nil {
			t.Errorf("invalid SNI %q accepted", sni)
		}
	}
}

func TestStartUsesArmanTurboScanByDefault(t *testing.T) {
	manager, _, args, _ := testManager(t, func(context.Context, string) error { return nil })
	if _, err := manager.Start(context.Background(), Options{StartupTimeout: time.Second}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := strings.Join(args(), " "); !strings.Contains(got, "--scan turbo") {
		t.Fatalf("default WARP scan = %q, want --scan turbo", got)
	}
	if err := manager.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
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

func TestStartFallsBackAfterNoUsableGateway(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "aether")
	if err := os.WriteFile(binary, []byte("test executable placeholder"), 0700); err != nil {
		t.Fatal(err)
	}
	manager := New(binary, filepath.Join(dir, "private"))
	first := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	second := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	first.onStart = func() { manager.noteAetherLine("no usable MASQUE gateway found") }
	second.onStart = func() { manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345") }
	var calls int
	var firstEnv []string
	manager.startProcess = func(_ string, args, env []string) process {
		calls++
		if calls == 1 {
			firstEnv = append([]string(nil), env...)
			return first
		}
		return second
	}
	manager.probe = func(context.Context, string) error { return nil }
	if _, err := manager.Start(context.Background(), Options{StartupTimeout: time.Second}); err != nil {
		t.Fatalf("Start should recover using the next method: %v", err)
	}
	if calls != 2 {
		t.Fatalf("process starts = %d, want 2", calls)
	}
	if !strings.Contains(strings.Join(firstEnv, "\n"), "AETHER_MASQUE_SNI=") {
		t.Fatal("first automatic attempt should use the SNI method")
	}
	if !manager.Running() || !manager.TunnelReady() {
		t.Fatal("second method should leave a ready WARP process")
	}
	if err := manager.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestSupervisorRestartsUnexpectedAetherExit(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "aether")
	if err := os.WriteFile(binary, []byte("test executable placeholder"), 0700); err != nil {
		t.Fatal(err)
	}
	manager := New(binary, filepath.Join(dir, "private"))
	manager.restartDelay = func(int) time.Duration { return time.Millisecond }
	first := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	second := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	first.onStart = func() { manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345") }
	secondStarted := make(chan struct{})
	second.onStart = func() {
		manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345")
		close(secondStarted)
	}
	var mu sync.Mutex
	calls := 0
	manager.startProcess = func(_ string, _, _ []string) process {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return first
		}
		return second
	}
	manager.probe = func(context.Context, string) error { return nil }
	if _, err := manager.Start(context.Background(), Options{Way: "plain", StartupTimeout: time.Second}); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	first.once.Do(func() { close(first.exited) }) // simulate an unexpected process exit
	select {
	case <-secondStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not restart Aether after the process exited")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if manager.Running() && manager.TunnelReady() {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !manager.Running() || !manager.TunnelReady() {
		t.Fatal("restarted Aether should be running and tunnel-ready")
	}
	if err := manager.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestSupervisorRotatesAfterNoUsableGateway(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "aether")
	if err := os.WriteFile(binary, []byte("test executable placeholder"), 0700); err != nil {
		t.Fatal(err)
	}
	manager := New(binary, filepath.Join(dir, "private"))
	// If the supervisor does not rotate immediately, this long delay keeps
	// the test from passing by an ordinary crash restart.
	manager.restartDelay = func(int) time.Duration { return time.Hour }
	first := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	second := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	first.onStart = func() { manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345") }
	secondStarted := make(chan struct{})
	var secondEnv []string
	var mu sync.Mutex
	calls := 0
	manager.startProcess = func(_ string, _ []string, env []string) process {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return first
		}
		secondEnv = append([]string(nil), env...)
		return second
	}
	second.onStart = func() {
		manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345")
		close(secondStarted)
	}
	manager.probe = func(context.Context, string) error { return nil }
	if _, err := manager.Start(context.Background(), Options{StartupTimeout: time.Second}); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	manager.noteAetherLine("no usable MASQUE gateway found")
	select {
	case <-secondStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not rotate to the next automatic method after no gateway answered")
	}
	if strings.Contains(strings.Join(secondEnv, "\n"), "AETHER_MASQUE_SNI=") {
		t.Fatalf("second automatic method should be plain, but SNI override remains: %v", secondEnv)
	}
	if err := manager.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestRestartBackoffIsBounded(t *testing.T) {
	want := []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, time.Minute}
	for i, expected := range want {
		if got := defaultRestartDelay(i); got != expected {
			t.Fatalf("delay(%d)=%s, want %s", i, got, expected)
		}
	}
}

func TestStartUsesHTTP2ForDirectAndConfiguredUpstream(t *testing.T) {
	for _, upstream := range []string{"", "socks5://user:secret@127.0.0.1:1080"} {
		t.Run(map[bool]string{true: "configured_upstream", false: "direct"}[upstream != ""], func(t *testing.T) {
			manager, _, args, env := testManager(t, func(context.Context, string) error { return nil })
			_, err := manager.Start(context.Background(), Options{UpstreamURL: upstream})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer manager.Stop()
			joinedArgs := strings.Join(args(), " ")
			if strings.Contains(joinedArgs, "secret") || !strings.Contains(joinedArgs, "--h2") || strings.Contains(joinedArgs, "--h3") || !strings.Contains(joinedArgs, "--dual") ||
				!strings.Contains(joinedArgs, "--startup-secs 75") {
				t.Fatalf("unexpected command arguments: %q", joinedArgs)
			}
			found := false
			for _, item := range env() {
				if item == "AETHER_UPSTREAM="+upstream {
					found = true
				}
			}
			if found != (upstream != "") {
				t.Fatalf("AETHER_UPSTREAM present=%v, want %v", found, upstream != "")
			}
			if !strings.Contains(strings.Join(env(), "\n"), "AETHER_MASQUE_MTU=1280") {
				t.Fatal("default WARP MTU must match Arman's 1280-byte engine tuning")
			}
		})
	}
}

func TestStartAppliesAdvancedAetherOptions(t *testing.T) {
	manager, _, args, env := testManager(t, func(context.Context, string) error { return nil })
	_, err := manager.Start(context.Background(), Options{
		ScanMode: "turbo", SNI: "warp.example", IP: "v4",
		Endpoint: "162.159.192.1:2408", MTU: 1280,
		Transport: "h3", Noize: "gfw", Fingerprint: "chrome",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer manager.Stop()
	joinedArgs := strings.Join(args(), " ")
	for _, want := range []string{"--h3", "--scan turbo", "--noize gfw"} {
		if !strings.Contains(joinedArgs, want) {
			t.Fatalf("arguments %q do not contain %q", joinedArgs, want)
		}
	}
	joinedEnv := strings.Join(env(), "\n")
	for _, want := range []string{
		"AETHER_MASQUE_SNI=warp.example",
		"AETHER_IP=v4",
		"AETHER_PEER=162.159.192.1:2408",
		"AETHER_MASQUE_MTU=1280",
		"AETHER_NOIZE=gfw",
		"AETHER_TLS_CIPHERS=ALL:!aPSK:!ECDSA+SHA1:!3DES",
		"AETHER_TLS_ALPS=new",
	} {
		if !strings.Contains(joinedEnv, want) {
			t.Fatalf("environment does not contain %q", want)
		}
	}
}

func TestStartAppliesSelectedGatewayWay(t *testing.T) {
	manager, _, args, env := testManager(t, func(context.Context, string) error { return nil })
	_, err := manager.Start(context.Background(), Options{Way: "fragment"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer manager.Stop()
	joinedArgs := strings.Join(args(), " ")
	if !strings.Contains(joinedArgs, "--fragment-size 100-200") || !strings.Contains(joinedArgs, "--fragment-delay 1-3") {
		t.Fatalf("fragment way args missing: %q", joinedArgs)
	}
	if !strings.Contains(strings.Join(env(), "\n"), "AETHER_MASQUE_H2_FRAGMENT_SNI=1") {
		t.Fatal("fragment SNI environment setting missing")
	}
}

func TestStartRejectsUnknownFingerprintBeforeStartingChild(t *testing.T) {
	manager, child, _, _ := testManager(t, func(context.Context, string) error { return nil })
	_, err := manager.Start(context.Background(), Options{Fingerprint: "safari"})
	if err == nil {
		t.Fatal("expected unsupported TLS fingerprint to be rejected")
	}
	select {
	case <-child.waiting:
		t.Fatal("child must not start for invalid fingerprint")
	default:
	}
}

func TestStartRejectsIncompatibleNoizeBeforeStartingChild(t *testing.T) {
	manager, child, _, _ := testManager(t, func(context.Context, string) error { return nil })
	_, err := manager.Start(context.Background(), Options{Transport: "h2", Noize: "gfw"})
	if err == nil {
		t.Fatal("expected HTTP/3-only noize to be rejected")
	}
	select {
	case <-child.waiting:
		t.Fatal("child must not start for invalid options")
	default:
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
	child.onStart = nil
	_, err := manager.Start(context.Background(), Options{Way: "plain", StartupTimeout: 20 * time.Millisecond})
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

func TestDialContextUsesOnlyRunningLoopbackSOCKS5(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	manager := New("/unused", "/unused")
	manager.setEndpoint(listener.Addr().String())
	manager.tunnelReady.Store(true)
	serverErr := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		greeting := make([]byte, 3)
		if _, err := io.ReadFull(conn, greeting); err != nil {
			serverErr <- err
			return
		}
		if string(greeting) != string([]byte{0x05, 0x01, 0x00}) {
			serverErr <- errors.New("unexpected SOCKS5 greeting")
			return
		}
		if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
			serverErr <- err
			return
		}
		header := make([]byte, 4)
		if _, err := io.ReadFull(conn, header); err != nil {
			serverErr <- err
			return
		}
		if header[0] != 0x05 || header[1] != 0x01 {
			serverErr <- errors.New("expected SOCKS5 CONNECT")
			return
		}
		var hostLen int
		switch header[3] {
		case 0x01:
			hostLen = 4
		case 0x04:
			hostLen = 16
		case 0x03:
			length := []byte{0}
			if _, err := io.ReadFull(conn, length); err != nil {
				serverErr <- err
				return
			}
			hostLen = int(length[0])
		default:
			serverErr <- errors.New("unknown SOCKS5 address type")
			return
		}
		target := make([]byte, hostLen+2)
		if _, err := io.ReadFull(conn, target); err != nil {
			serverErr <- err
			return
		}
		if header[3] == 0x03 && string(target[:hostLen]) != "mozilla.example" {
			serverErr <- errors.New("SOCKS5 did not receive the remote hostname")
			return
		}
		_, err = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
		serverErr <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := manager.DialContext(ctx, "tcp", "mozilla.example:443")
	if err != nil {
		t.Fatalf("DialContext: %v", err)
	}
	_ = conn.Close()
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
}

func TestDialContextFailsClosedWhenStoppedOrUDPRequested(t *testing.T) {
	manager := New("/unused", "/unused")
	if _, err := manager.DialContext(context.Background(), "tcp", "mozilla.example:443"); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("stopped manager error = %v, want ErrNotRunning", err)
	}
	manager.setEndpoint("127.0.0.1:1")
	if _, err := manager.DialContext(context.Background(), "udp", "mozilla.example:443"); err == nil {
		t.Fatal("expected UDP to be rejected by the TCP-only WARP dialer")
	}
}

func TestDialContextRejectsKnownUnreadyTunnel(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	manager := New("/unused", "/unused")
	manager.setEndpoint(listener.Addr().String())
	if _, err := manager.DialContext(context.Background(), "tcp", "mozilla.example:443"); !errors.Is(err, ErrTunnelNotReady) {
		t.Fatalf("DialContext error = %v, want ErrTunnelNotReady", err)
	}
	_ = listener.Close()
}

func TestWaitTunnelReadyBridgesBriefReconnect(t *testing.T) {
	manager := New("/unused", "/unused")
	go func() {
		time.Sleep(40 * time.Millisecond)
		manager.tunnelReady.Store(true)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := manager.waitTunnelReady(ctx, 300*time.Millisecond); err != nil {
		t.Fatalf("waitTunnelReady should bridge a brief reconnect: %v", err)
	}
}

func TestWaitTunnelReadyFailsClosedAfterGracePeriod(t *testing.T) {
	manager := New("/unused", "/unused")
	started := time.Now()
	err := manager.waitTunnelReady(context.Background(), 30*time.Millisecond)
	if !errors.Is(err, ErrTunnelNotReady) {
		t.Fatalf("waitTunnelReady error = %v, want ErrTunnelNotReady", err)
	}
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("bounded readiness wait took too long: %s", elapsed)
	}
}

func TestWaitTunnelReadyHonorsCallerCancellation(t *testing.T) {
	manager := New("/unused", "/unused")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := manager.waitTunnelReady(ctx, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("waitTunnelReady error = %v, want context.Canceled", err)
	}
}

func TestTunnelReadyRequiresSOCKSListenerSignal(t *testing.T) {
	manager := New("/unused", "/unused")
	if manager.TunnelReady() {
		t.Fatal("new manager must not report a ready tunnel")
	}
	manager.noteAetherLine("[+] using cloudflare edge 162.159.198.33:443")
	if manager.TunnelReady() {
		t.Fatal("selecting a Cloudflare gateway must not mark the MASQUE data path ready")
	}
	manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345")
	if !manager.TunnelReady() {
		t.Fatal("SOCKS listener after MASQUE setup should mark the tunnel ready")
	}
	manager.noteAetherLine("reconnecting")
	if manager.TunnelReady() {
		t.Fatal("reconnecting must clear tunnel readiness")
	}
	noGateway := make(chan struct{}, 1)
	manager.eventMu.Lock()
	manager.noGateway = noGateway
	manager.eventMu.Unlock()
	manager.noteAetherLine("no usable MASQUE gateway found")
	select {
	case <-noGateway:
	default:
		t.Fatal("no-gateway event was not forwarded to the startup supervisor")
	}
}

func TestStartupWaysHonorsExplicitChoiceAndAutoFallback(t *testing.T) {
	if got := strings.Join(startupWays(Options{Way: "fragment"}), ","); got != "fragment" {
		t.Fatalf("explicit way = %q", got)
	}
	if got := strings.Join(startupWays(Options{}), ","); got != "sni,plain,fragment,fragment-fine" {
		t.Fatalf("automatic ways = %q", got)
	}
	if got := strings.Join(startupWays(Options{SNI: "custom.example"}), ","); got != "sni,fragment,fragment-fine" {
		t.Fatalf("custom-SNI automatic ways = %q", got)
	}
}
func TestInfoParsesGatewayAndWarpExit(t *testing.T) {
	manager := New("/unused", "/unused")
	manager.noteAetherLine("[+] using cloudflare edge 162.159.192.2:2408")
	manager.noteAetherLine("[+] masque exit: 198.51.100.10, IR via FRA, 42ms to cloudflare, warp on")
	info := manager.Info()
	if info.Gateway != "162.159.192.2:2408" {
		t.Fatalf("gateway = %q", info.Gateway)
	}
	if info.Colo != "FRA" || info.Latency != "42ms" {
		t.Fatalf("colo=%q latency=%q", info.Colo, info.Latency)
	}
	if !strings.Contains(info.Exit, "IR via FRA") {
		t.Fatalf("exit = %q", info.Exit)
	}
}


func TestAutomaticWayPreferenceRotatesWithoutChangingExplicitChoice(t *testing.T) {
	got := strings.Join(startupWays(Options{PreferredWay: "fragment"}), ",")
	if got != "fragment,fragment-fine,sni,plain" {
		t.Fatalf("preferred automatic order = %q", got)
	}
	got = strings.Join(startupWays(Options{SNI: "custom.example", PreferredWay: "fragment-fine"}), ",")
	if got != "fragment-fine,sni,fragment" {
		t.Fatalf("custom-SNI preferred order = %q", got)
	}
	if got := nextAutomaticWay("sni", Options{}); got != "plain" {
		t.Fatalf("next automatic way = %q, want plain", got)
	}
	if got := nextAutomaticWay("plain", Options{Way: "plain"}); got != "" {
		t.Fatalf("explicit method should not rotate, got %q", got)
	}
}

func TestSupervisorWaitsUntilNetworkReturns(t *testing.T) {
	manager := New("/unused", "/unused")
	manager.SetNetworkAvailable(false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan bool, 1)
	go func() { finished <- manager.waitForNetwork(ctx) }()
	select {
	case <-finished:
		t.Fatal("supervisor should wait while the physical network is offline")
	case <-time.After(25 * time.Millisecond):
	}
	manager.SetNetworkAvailable(true)
	select {
	case ok := <-finished:
		if !ok {
			t.Fatal("supervisor should resume when the network returns")
		}
	case <-time.After(time.Second):
		t.Fatal("supervisor did not resume after network recovery")
	}
}


func TestWritePreferredGatewaysCreatesAetherLastConnectionFile(t *testing.T) {
	dir := t.TempDir()
	err := writePreferredGateways(dir, []string{
		"162.159.192.2:2408",
		"not-an-ip:2408",
		"162.159.192.3:2408",
		"162.159.192.2:2408",
	}, "profile-7", "carrier-3")
	if err != nil {
		t.Fatalf("writePreferredGateways: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "aether-masque-lastconn.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		"peer = \"162.159.192.2:2408\"",
		"profile = \"profile-7\"",
		"carrier = \"carrier-3\"",
		"\"162.159.192.3:2408\"",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("last connection file %q missing %q", got, want)
		}
	}
	if strings.Contains(got, "not-an-ip") || strings.Count(got, "162.159.192.2:2408") != 2 {
		t.Fatalf("invalid or duplicate gateway was written: %q", got)
	}
}


func TestWriteEmptyPreferredGatewaysPreservesAethersLastConnection(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aether-masque-lastconn.toml")
	original := "peer = \"162.159.192.2:2408\"\nprofile = \"profile-7\"\ncarrier = \"carrier-3\"\n"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writePreferredGateways(dir, nil, "", ""); err != nil {
		t.Fatalf("writePreferredGateways with empty history: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Aether's last connection was removed: %v", err)
	}
	if string(got) != original {
		t.Fatalf("Aether's last connection changed: got %q, want %q", got, original)
	}
}


func TestReadAetherGatewayMetadata(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aether-masque-lastconn.toml")
	if err := os.WriteFile(path, []byte("peer = \"162.159.192.2:2408\"\nprofile = \"profile-7\"\ncarrier = \"carrier-3\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	profile, carrier := readAetherGatewayMetadata(dir)
	if profile != "profile-7" || carrier != "carrier-3" {
		t.Fatalf("metadata profile=%q carrier=%q", profile, carrier)
	}
}


func TestStartDoesNotSpawnAetherAfterCancellationDuringGatewayPreflight(t *testing.T) {
	manager, _, _, _ := testManager(t, func(context.Context, string) error { return nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	oldProbe := probeAutomaticSNI
	defer func() { probeAutomaticSNI = oldProbe }()
	probeAutomaticSNI = func(context.Context, string, string) (bool, error) {
		cancel()
		return false, context.Canceled
	}

	var starts int
	manager.startProcess = func(string, []string, []string) process {
		starts++
		return &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	}

	_, err := manager.Start(ctx, Options{
		Way: "plain",
		PreferredGateways: []string{"192.0.2.1:443"},
		StartupTimeout: time.Second,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Start error = %v, want context.Canceled", err)
	}
	if starts != 0 {
		t.Fatalf("Aether process starts = %d, want 0 after cancellation", starts)
	}
}


func TestRestartForNetworkChangeRestartsSupervisedTunnel(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "aether")
	if err := os.WriteFile(binary, []byte("test executable placeholder"), 0700); err != nil {
		t.Fatal(err)
	}
	manager := New(binary, filepath.Join(dir, "private"))
	manager.restartDelay = func(int) time.Duration { return 10 * time.Second }
	manager.shortTunnelCuts = 2
	first := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	second := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	first.onStart = func() { manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345") }
	secondStarted := make(chan struct{})
	second.onStart = func() {
		manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345")
		close(secondStarted)
	}
	var mu sync.Mutex
	calls := 0
	manager.startProcess = func(_ string, _, _ []string) process {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return first
		}
		return second
	}
	manager.probe = func(context.Context, string) error { return nil }
	if _, err := manager.Start(context.Background(), Options{StartupTimeout: time.Second}); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	manager.SetNetworkAvailable(false)
	if !manager.RestartForNetworkChange() {
		t.Fatal("network change should restart the supervised Aether child")
	}
	manager.SetNetworkAvailable(true)
	if manager.TunnelReady() {
		t.Fatal("old tunnel must be marked not ready while its process is replaced")
	}
	select {
	case <-secondStarted:
	case <-time.After(time.Second):
		t.Fatal("supervisor applied crash backoff instead of restarting immediately after the network changed")
	}
	if manager.shortTunnelCuts != 0 {
		t.Fatalf("network rebind must reset the old path's short-tunnel streak: cuts=%d, want 0", manager.shortTunnelCuts)
	}
	if !manager.Running() || !manager.TunnelReady() {
		t.Fatal("replacement Aether process should be running and tunnel-ready")
	}
	if err := manager.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestRestartForNetworkChangeRequiresActiveSupervisor(t *testing.T) {
	manager := New("/unused", "/unused")
	if manager.RestartForNetworkChange() {
		t.Fatal("must not claim a restart when no supervisor owns a child")
	}
}


// Three short-lived MASQUE tunnels trigger the same Auto-method rotation
// signal as Arman's engine; a stable tunnel resets the consecutive count.
func TestRepeatedShortTunnelEndsRequestMethodRotation(t *testing.T) {
	manager := &Manager{shortTunnel: make(chan struct{}, 1)}
	now := time.Now()
	for i := 0; i < 3; i++ {
		manager.eventMu.Lock()
		manager.tunnelUpAt = now.Add(-30 * time.Second)
		manager.eventMu.Unlock()
		got := manager.noteTunnelEnded(now)
		if got != (i == 2) {
			t.Fatalf("short tunnel %d rotation=%t, want %t", i+1, got, i == 2)
		}
		now = now.Add(2 * time.Minute)
	}
	select {
	case <-manager.shortTunnel:
	default:
		t.Fatal("third short tunnel did not notify the supervisor")
	}
}

// A tunnel that lasted at least one minute clears the consecutive short-cut
// streak, so occasional network changes do not rotate the method.
func TestLongTunnelResetsShortTunnelStreak(t *testing.T) {
	manager := &Manager{shortTunnel: make(chan struct{}, 1), shortTunnelEnds: 2}
	now := time.Now()
	manager.eventMu.Lock()
	manager.tunnelUpAt = now.Add(-time.Minute)
	manager.eventMu.Unlock()
	if manager.noteTunnelEnded(now) {
		t.Fatal("a long-lived tunnel must not trigger method rotation")
	}
	manager.eventMu.Lock()
	got := manager.shortTunnelEnds
	manager.eventMu.Unlock()
	if got != 0 {
		t.Fatalf("short tunnel streak=%d, want 0 after a stable tunnel", got)
	}
}


// Stop must cancel a supervisor-driven Start while that Start holds m.mu
// waiting for a replacement tunnel. Otherwise disconnect can block for the
// full Aether startup deadline after an unexpected child exit.
func TestStopCancelsSupervisorRestartDuringStartup(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "aether")
	if err := os.WriteFile(binary, []byte("test executable placeholder"), 0700); err != nil {
		t.Fatal(err)
	}
	manager := New(binary, filepath.Join(dir, "private"))
	manager.restartDelay = func(int) time.Duration { return time.Millisecond }

	first := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	second := &fakeProcess{waiting: make(chan struct{}), exited: make(chan struct{})}
	first.onStart = func() {
		manager.noteAetherLine("[+] socks5 server listening on 127.0.0.1:12345")
	}
	var calls atomic.Int32
	manager.startProcess = func(_ string, _, _ []string) process {
		if calls.Add(1) == 1 {
			return first
		}
		return second
	}
	var probes atomic.Int32
	manager.probe = func(ctx context.Context, _ string) error {
		if probes.Add(1) == 1 {
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}
	if _, err := manager.Start(context.Background(), Options{Way: "plain", StartupTimeout: 10 * time.Second}); err != nil {
		t.Fatalf("initial Start: %v", err)
	}
	first.once.Do(func() { close(first.exited) })

	select {
	case <-second.waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not begin its replacement Start")
	}

	done := make(chan error, 1)
	go func() { done <- manager.Stop() }()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, ErrNotRunning) {
			t.Fatalf("Stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop waited for the replacement tunnel startup deadline instead of cancelling it")
	}
	if manager.Running() {
		t.Fatal("manager should be stopped after cancelling replacement startup")
	}
}


// A pending dial must not follow readiness from a replacement Aether process
// back to the old loopback port captured before the reconnect.
func TestEndpointIsCurrentRejectsReplacedLoopback(t *testing.T) {
	manager := New("/unused", "/unused")
	manager.setEndpoint("127.0.0.1:41001")
	if !manager.endpointIsCurrent("127.0.0.1:41001") {
		t.Fatal("active endpoint should match")
	}

	// Start holds mu while it waits for Aether readiness. Endpoint readers
	// must not wait for that potentially 130-second operation.
	manager.mu.Lock()
	read := make(chan string, 1)
	go func() { read <- manager.Endpoint() }()
	select {
	case got := <-read:
		if got != "127.0.0.1:41001" {
			manager.mu.Unlock()
			t.Fatalf("endpoint while startup mutex is held = %q", got)
		}
	case <-time.After(250 * time.Millisecond):
		manager.mu.Unlock()
		t.Fatal("Endpoint blocked behind the startup mutex")
	}

	// DialContext must also honor its own deadline while Start owns mu.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	dialDone := make(chan error, 1)
	go func() {
		_, err := manager.DialContext(ctx, "tcp", "mozilla.example:443")
		dialDone <- err
	}()
	select {
	case err := <-dialDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			manager.mu.Unlock()
			t.Fatalf("DialContext error = %v, want caller deadline", err)
		}
	case <-time.After(250 * time.Millisecond):
		manager.mu.Unlock()
		t.Fatal("DialContext blocked behind the startup mutex instead of honoring its deadline")
	}
	manager.mu.Unlock()

	manager.setEndpoint("127.0.0.1:41002")
	if manager.endpointIsCurrent("127.0.0.1:41001") {
		t.Fatal("a dial holding the previous endpoint must be rejected after replacement")
	}
	if !manager.endpointIsCurrent("127.0.0.1:41002") {
		t.Fatal("the current endpoint should remain usable")
	}
}


// Running is used by UI status and health checks while Start holds mu for
// the complete readiness window. It must remain a non-blocking observation.
func TestRunningDoesNotBlockBehindStartupMutex(t *testing.T) {
	manager := New("/unused", "/unused")
	manager.running.Store(true)
	manager.mu.Lock()
	result := make(chan bool, 1)
	go func() { result <- manager.Running() }()
	select {
	case got := <-result:
		manager.mu.Unlock()
		if !got {
			t.Fatal("Running should report the atomic child state")
		}
	case <-time.After(250 * time.Millisecond):
		manager.mu.Unlock()
		t.Fatal("Running blocked behind the startup mutex")
	}
}
