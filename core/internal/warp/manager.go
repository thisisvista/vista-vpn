// Package warp manages the optional Aether process used as Vista's WARP
// transport. It deliberately does not change Vista's global resolver: callers
// decide which traffic is routed through the returned loopback SOCKS5 endpoint.
package warp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	xproxy "golang.org/x/net/proxy"

	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/securefile"
)

var (
	ErrAlreadyRunning = errors.New("WARP engine is already running")
	ErrNotRunning     = errors.New("WARP engine is not running")
	ErrTunnelNotReady = errors.New("WARP MASQUE data path is not ready")
)

const (
	// Match Arman's bounded WARP readiness window across automatic fallback ways.
	defaultStartupTimeout      = 130 * time.Second
	defaultAetherStartupSecs = "75"
	readinessInterval         = 200 * time.Millisecond
)

// Options controls one Aether process. UpstreamURL, when supplied, is passed
// through AETHER_UPSTREAM rather than argv so proxy credentials do not appear
// in the process command line.
type Options struct {
	StartupTimeout time.Duration
	ScanMode       string
	UpstreamURL    string
	SNI            string
	IP             string
	Endpoint       string
	MTU            int
	Transport      string
	Noize          string
	Fingerprint    string
	Way            string
	// PreferredWay is the last automatically selected method for this network.
	// An explicit Way always takes precedence.
	PreferredWay   string
	PreferredSNI    string
	SNICandidates    []string
	OperatorKey     string
	PreferredGateways []string
	// PreferredProfile and PreferredCarrier restore the last working Aether
	// gateway profile for this network/operator.
	PreferredProfile string
	PreferredCarrier string
	// OnReady reports a confirmed tunnel and its Aether diagnostics.
	OnReady        func(string, Info)
	// OnGatewayCheck reports a completed remembered-gateway preflight.
	OnGatewayCheck func(answered, silent []string)
}

type process interface {
	Start() error
	Wait() error
	Kill() error
}

type commandProcess struct {
	cmd    *exec.Cmd
	output *aetherOutputWriter
}

func (p *commandProcess) Start() error { return p.cmd.Start() }
func (p *commandProcess) Wait() error {
	err := p.cmd.Wait()
	if p.output != nil {
		p.output.Flush()
	}
	return err
}
func (p *commandProcess) Kill() error { return p.cmd.Process.Kill() }

// aetherOutputWriter sends Aether diagnostics to the core log. Routine engine
// chatter is DEBUG-only; failures remain visible in ordinary logs.
type aetherOutputWriter struct {
	mu      sync.Mutex
	pending []byte
	onLine  func(string)
}

func (w *aetherOutputWriter) Write(p []byte) (int, error) {
	n := len(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pending = append(w.pending, p...)
	for {
		at := bytes.IndexByte(w.pending, '\n')
		if at < 0 {
			break
		}
		w.logLine(strings.TrimSpace(string(w.pending[:at])))
		w.pending = append(w.pending[:0], w.pending[at+1:]...)
	}
	if len(w.pending) > 4096 {
		w.logLine(strings.TrimSpace(string(w.pending[:4096])) + " [truncated]")
		w.pending = append(w.pending[:0], w.pending[4096:]...)
	}
	return n, nil
}

func (w *aetherOutputWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.logLine(strings.TrimSpace(string(w.pending)))
	w.pending = nil
}

func (w *aetherOutputWriter) logLine(line string) {
	if line == "" {
		return
	}
	if w.onLine != nil {
		w.onLine(line)
	}
	lower := strings.ToLower(line)
	if strings.Contains(line, "[-]") || strings.Contains(lower, "failed") ||
		strings.Contains(lower, "error") || strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "refused") {
		logx.Warn("Aether: %s", line)
		return
	}
	logx.Debug("Aether: %s", line)
}

// Manager owns at most one Aether child process.
type Info struct {
	Gateway string
	SNI     string
	Exit    string
	Colo    string
	Latency string
	Profile string
	Carrier string
}

// Manager owns at most one Aether child process.
type Manager struct {
	// startMu serializes Start calls. startCancelMu is deliberately separate
	// from mu: Stop must cancel a supervisor-driven Start while that Start
	// holds mu waiting for Aether's tunnel readiness.
	startMu        sync.Mutex
	startCancelMu  sync.Mutex
	stopMu         sync.Mutex
	startCancel    context.CancelFunc
	stopRequested  bool

	mu           sync.Mutex
	// endpointMu keeps loopback endpoint reads independent of mu: Start holds
	// mu while waiting for Aether readiness, but in-flight DialContext calls
	// must still be able to observe the old/new endpoint and honor their context.
	endpointMu   sync.RWMutex
	infoMu       sync.Mutex
	info         Info
	binary       string
	dataDir      string
	child        process
	done         chan error
	endpoint     string
	running      atomic.Bool // avoids blocking status/health checks behind Start's readiness wait
	tunnelReady  atomic.Bool
	startProcess func(binary string, args, env []string) process
	probe        func(context.Context, string) error
	eventMu      sync.Mutex
	noGateway    chan struct{}
	shortTunnel  chan struct{}
	tunnelUpAt   time.Time // guarded by eventMu
	shortTunnelEnds int    // guarded by eventMu
	supervisorCancel context.CancelFunc
	supervisorDone chan struct{}
	supervisorActive bool
	restartDelay func(int) time.Duration
	processStartedAt time.Time
	activeWay        string
	shortTunnelCuts  int
	networkRestarted atomic.Bool
	networkMu        sync.Mutex
	networkAvailable bool
	networkChanged   chan struct{}
}

// New creates a manager for the pinned Aether executable and private data
// directory. It does not start the engine.
func New(binary, dataDir string) *Manager {
	m := &Manager{
		binary:  binary,
		dataDir: dataDir,
		probe:   probeSOCKS5,
		restartDelay: defaultRestartDelay,
		networkAvailable: true,
		networkChanged: make(chan struct{}, 1),
	}
	m.startProcess = func(binary string, args, env []string) process {
		cmd := exec.Command(binary, args...)
		cmd.Dir = m.dataDir
		cmd.Env = env
		hideWindow(cmd)
		output := &aetherOutputWriter{onLine: m.noteAetherLine}
		cmd.Stdout = output
		cmd.Stderr = output
		return &commandProcess{cmd: cmd, output: output}
	}
	return m
}

// Start tries the selected Aether method (or the ordered Auto methods) until
// Aether reports an established MASQUE tunnel and the local SOCKS5 endpoint
// responds. The startup deadline covers the complete fallback sequence.
func (m *Manager) Start(ctx context.Context, options Options) (string, error) {
	m.startMu.Lock()
	defer m.startMu.Unlock()

	startCtx, cancelStart := context.WithCancel(ctx)
	m.startCancelMu.Lock()
	if m.stopRequested {
		m.startCancelMu.Unlock()
		cancelStart()
		return "", context.Canceled
	}
	m.startCancel = cancelStart
	m.startCancelMu.Unlock()
	defer func() {
		cancelStart()
		m.startCancelMu.Lock()
		m.startCancel = nil
		m.startCancelMu.Unlock()
	}()

	m.mu.Lock()
	defer m.mu.Unlock()

	if m.child != nil {
		return "", ErrAlreadyRunning
	}
	if err := m.validate(); err != nil {
		return "", err
	}
	if err := securefile.EnsurePrivateDir(m.dataDir); err != nil {
		return "", fmt.Errorf("prepare private WARP directory: %w", err)
	}
	upstream, err := validateUpstream(options.UpstreamURL)
	if err != nil {
		return "", err
	}
	if err := validateOptions(options); err != nil {
		return "", err
	}
	scan := options.ScanMode
	if scan == "" {
		// Arman's automatic gateway scan is Turbo: take the first gateway that answers.
		scan = "turbo"
	}
	switch scan {
	case "turbo", "balanced", "thorough", "verified", "ironclad":
	default:
		return "", fmt.Errorf("unsupported WARP scan mode %q", scan)
	}

	m.tunnelReady.Store(false)
	m.infoMu.Lock()
	m.info = Info{}
	m.infoMu.Unlock()
	endpoint, err := reserveLoopbackEndpoint()
	if err != nil {
		return "", fmt.Errorf("reserve WARP loopback endpoint: %w", err)
	}
	transport := options.Transport
	if transport == "" {
		transport = "h2"
	}
	args := []string{
		"--masque",
		"--" + transport,
		"--bind", endpoint,
		"--config", filepath.Join(m.dataDir, "aether.toml"),
		"--masque-config", filepath.Join(m.dataDir, "aether-masque.toml"),
		"--scan", scan,
		"--quick-reconnect",
		"--dual",
		"--startup-secs", defaultAetherStartupSecs,
	}
	noize := options.Noize
	if noize == "" {
		noize = "firewall"
	}
	if transport == "h3" {
		args = append(args, "--noize", noize)
	}

	// Credentials and manual engine settings travel in the environment,
	// never in argv. Remove inherited AETHER_* overrides first.
	env := withoutEnv(os.Environ(),
		"AETHER_UPSTREAM", "AETHER_MASQUE_SNI", "AETHER_IP", "AETHER_PEER",
		"AETHER_MASQUE_MTU", "AETHER_NOIZE", "AETHER_SCAN",
		"AETHER_TLS_CIPHERS", "AETHER_TLS13_CIPHERS", "AETHER_TLS_GROUPS",
		"AETHER_TLS_KEY_SHARES", "AETHER_TLS_SIGALGS", "AETHER_TLS_CERT_COMPRESSION",
		"AETHER_TLS_ALPS", "AETHER_TLS_TRUST_ANCHORS", "AETHER_TLS_SERVER_PADDING",
		"AETHER_ENABLE_GREASE_SIGALGS", "AETHER_ENABLE_ECH_GREASE",
		"AETHER_DISABLE_GREASE", "AETHER_DISABLE_SESSION_TICKET",
		"AETHER_DISABLE_EXTENSION_PERMUTATION", "AETHER_MASQUE_H2_FRAGMENT_SNI")
	if upstream != "" {
		env = append(env, "AETHER_UPSTREAM="+upstream)
	}
	if options.SNI != "" {
		env = append(env, "AETHER_MASQUE_SNI="+options.SNI)
	}
	if options.IP != "" {
		env = append(env, "AETHER_IP="+options.IP)
	}
	if options.Endpoint != "" {
		env = append(env, "AETHER_PEER="+options.Endpoint)
	}
	if options.MTU != 0 {
		env = append(env, fmt.Sprintf("AETHER_MASQUE_MTU=%d", options.MTU))
	} else {
		// Match Arman's engineTuning: 1280 is the safe default for mobile
		// and PPPoE paths where a 1500-byte inner packet may be fragmented.
		env = append(env, "AETHER_MASQUE_MTU=1280")
	}
	if transport == "h3" && options.Noize != "" {
		env = append(env, "AETHER_NOIZE="+options.Noize)
	}
	env = append(env, fingerprintEnvironment(options.Fingerprint)...)
	timeout := options.StartupTimeout
	if timeout <= 0 {
		timeout = defaultStartupTimeout
	}
	startupCtx, startupCancel := context.WithTimeout(startCtx, timeout)
	defer startupCancel()
	ways := startupWays(options)
	var lastErr error
	for _, way := range ways {
		if err := startupCtx.Err(); err != nil {
			lastErr = err
			break
		}
		wayArgs, wayEnv, err := warpWay(way)
		if err != nil {
			return "", err
		}
		attemptArgs := append(append([]string(nil), args...), wayArgs...)
		attemptEnv := append(append([]string(nil), env...), wayEnv...)
		selectedSNI := strings.TrimSpace(options.SNI)
		if way == "sni" {
			selectedSNI, err = chooseAutomaticSNI(startupCtx, options)
			if err != nil {
				lastErr = fmt.Errorf("select WARP SNI: %w", err)
				logx.Warn("Aether: automatic SNI probe failed; trying the next connection method: %s", logx.Err(err))
				continue
			}
			attemptEnv = withoutEnv(attemptEnv, "AETHER_MASQUE_SNI")
			attemptEnv = append(attemptEnv, "AETHER_MASQUE_SNI="+selectedSNI)
			m.infoMu.Lock()
			m.info.SNI = selectedSNI
			m.infoMu.Unlock()
			logx.Info("Aether: selected SNI %s after direct TLS probes", selectedSNI)
		}
		preferred := options.PreferredGateways
		if len(preferred) > 0 && options.Endpoint == "" && transport != "h3" {
			checkName := selectedSNI
			if checkName == "" { checkName = "www.cloudflare.com" }
			var silent []string
			preferred, silent = checkPreferredGateways(startupCtx, preferred, checkName)
			if options.OnGatewayCheck != nil {
				options.OnGatewayCheck(append([]string(nil), preferred...), append([]string(nil), silent...))
			}
			if len(preferred) > 0 {
				logx.Info("Aether: %d remembered WARP gateways passed the TLS preflight", len(preferred))
			} else {
				logx.Info("Aether: no operator-preferred WARP gateway passed preflight; Aether will try its own last successful gateway before scanning")
			}
		}
		if options.Endpoint != "" || transport == "h3" {
			preferred = nil
		}
		if err := writePreferredGateways(m.dataDir, preferred, options.PreferredProfile, options.PreferredCarrier); err != nil {
			logx.Warn("Aether: could not prepare remembered gateways: %s", logx.Err(err))
		}
		noGateway := make(chan struct{}, 1)
		shortTunnel := make(chan struct{}, 1)
		m.eventMu.Lock()
		m.noGateway = noGateway
		m.shortTunnel = shortTunnel
		m.tunnelUpAt = time.Time{}
		m.shortTunnelEnds = 0
		m.eventMu.Unlock()
		m.tunnelReady.Store(false)
		// Disconnect may arrive during SNI or remembered-gateway preflight.
		// Do not spawn a fresh Aether process after startup has been cancelled.
		if err := startupCtx.Err(); err != nil {
			lastErr = err
			break
		}
		child := m.startProcess(m.binary, attemptArgs, attemptEnv)
		if err := child.Start(); err != nil {
			lastErr = fmt.Errorf("start WARP engine using %s: %w", way, err)
			continue
		}
		done := make(chan error, 1)
		m.child, m.done = child, done
		m.setEndpoint(endpoint)
		m.running.Store(true)
		go func() {
			waitErr := child.Wait()
			// Publish process exit before taking m.mu: Start holds that mutex
			// while waiting for startup failures to be reaped.
			m.running.Store(false)
			m.tunnelReady.Store(false)
			done <- waitErr
			close(done)
			m.mu.Lock()
			if m.child == child {
				m.child, m.done = nil, nil
				m.setEndpoint("")
				m.tunnelReady.Store(false)
			}
			m.mu.Unlock()
		}()
		err = m.waitInitialTunnelReady(startupCtx, endpoint, done, noGateway)
		if err == nil {
			m.processStartedAt = time.Now()
			m.activeWay = way
			info := m.Info()
			info.Profile, info.Carrier = readAetherGatewayMetadata(m.dataDir)
			m.infoMu.Lock()
			m.info.Profile, m.info.Carrier = info.Profile, info.Carrier
			m.infoMu.Unlock()
			if options.OnReady != nil {
				options.OnReady(way, info)
			}
			m.startSupervisorLocked(options)
			return endpoint, nil
		}
		lastErr = fmt.Errorf("WARP startup using %s: %w", way, err)
		_ = child.Kill()
		<-done
		if m.child == child {
			m.child, m.done = nil, nil
			m.setEndpoint("")
		}
		m.tunnelReady.Store(false)
		if startupCtx.Err() != nil {
			break
		}
	}
	m.eventMu.Lock()
	m.noGateway = nil
	m.eventMu.Unlock()
	if startupCtx.Err() != nil {
		return "", startupCtx.Err()
	}
	if lastErr == nil {
		lastErr = errors.New("no WARP connection method was available")
	}
	return "", lastErr
}

// Stop terminates the child and waits for it to exit. It is safe to call more
// than once; a stopped engine returns ErrNotRunning.
func (m *Manager) Stop() error {
	m.stopMu.Lock()
	defer m.stopMu.Unlock()

	// Cancel startup before waiting for mu. Start holds mu while waiting for
	// readiness, including when called by the lifetime supervisor; taking mu
	// first would make Disconnect wait for the full startup deadline.
	m.startCancelMu.Lock()
	m.stopRequested = true
	cancelStart := m.startCancel
	m.startCancelMu.Unlock()
	if cancelStart != nil {
		cancelStart()
	}
	defer func() {
		m.startCancelMu.Lock()
		m.stopRequested = false
		m.startCancelMu.Unlock()
	}()

	// Drain any Start already in flight or queued before stopping the child.
	// New Start calls see stopRequested and return without spawning Aether.
	m.startMu.Lock()
	startLocked := true
	unlockStart := func() {
		if startLocked {
			m.startMu.Unlock()
			startLocked = false
		}
	}
	defer unlockStart()

	m.mu.Lock()
	if m.supervisorCancel != nil {
		m.supervisorCancel()
	}
	supervisorDone := m.supervisorDone
	child, done := m.child, m.done
	if child == nil {
		m.running.Store(false)
		m.mu.Unlock()
		unlockStart()
		if supervisorDone != nil {
			<-supervisorDone
			return nil
		}
		return ErrNotRunning
	}
	m.setEndpoint("")
	m.tunnelReady.Store(false)
	m.mu.Unlock()

	if err := child.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		select {
		case <-done:
			// The child may have exited between the caller's state check
			// and Kill. A completed Wait means there is nothing left to stop.
		case <-time.After(2 * time.Second):
			unlockStart()
			return fmt.Errorf("stop WARP engine: %w", err)
		}
	} else {
		<-done
	}
	m.mu.Lock()
	if m.child == child {
		m.child, m.done = nil, nil
		m.setEndpoint("")
		m.tunnelReady.Store(false)
	}
	m.mu.Unlock()
	unlockStart()
	if supervisorDone != nil {
		<-supervisorDone
	}
	return nil
}

// defaultRestartDelay follows Arman's bounded restart backoff.
func defaultRestartDelay(attempt int) time.Duration {
	steps := [...]time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute}
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(steps) {
		attempt = len(steps) - 1
	}
	return steps[attempt]
}

// startSupervisorLocked starts one lifetime supervisor. Start holds m.mu.
func (m *Manager) startSupervisorLocked(options Options) {
	if m.supervisorActive {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.supervisorCancel, m.supervisorDone, m.supervisorActive = cancel, done, true
	go m.supervise(ctx, options, done)
}

// supervise restarts Aether after an unexpected exit or a lost MASQUE
// gateway. Aether handles ordinary in-process reconnects itself.
func (m *Manager) supervise(ctx context.Context, options Options, finished chan struct{}) {
	defer func() {
		m.mu.Lock()
		m.supervisorCancel, m.supervisorDone, m.supervisorActive = nil, nil, false
		m.mu.Unlock()
		close(finished)
	}()
	attempt := 0
	methodRotations := 0
	for {
		m.mu.Lock()
		child, processDone, startedAt, activeWay := m.child, m.done, m.processStartedAt, m.activeWay
		m.eventMu.Lock()
		noGateway := m.noGateway
		shortTunnel := m.shortTunnel
		m.eventMu.Unlock()
		m.mu.Unlock()
		cutShort := false
		noGatewayTriggered := false
		networkWasAvailable := true

		if child == nil || processDone == nil {
			select {
			case <-ctx.Done():
				return
			default:
			}
		} else {
			select {
			case <-ctx.Done():
				return
			case <-processDone:
			case <-noGateway:
				noGatewayTriggered = true
				m.networkMu.Lock()
				networkWasAvailable = m.networkAvailable
				m.networkMu.Unlock()
				_ = child.Kill()
				<-processDone
			case <-shortTunnel:
				// Match Arman's cut-short policy: three tunnel losses soon
				// after readiness end this Aether process so Auto can rotate.
				cutShort = true
				_ = child.Kill()
				<-processDone
			}
		}
		if ctx.Err() != nil {
			return
		}
		// Only judge a short tunnel while the physical network is up. A
		// process that exits during an outage must not count against its method.
		if !m.waitForNetwork(ctx) {
			return
		}
		// Android deliberately replaces Aether when the underlying Network
		// handle changes. That is not a tunnel failure: preserve the selected
		// method and restart immediately instead of applying failure backoff.
		// A no-gateway result during a known outage is not evidence that
		// this method is wrong for the network. Match Arman's networkLost
		// handling: retry the same method once connectivity returns.
		networkRestart := m.networkRestarted.Swap(false) || (noGatewayTriggered && !networkWasAvailable)
		if networkRestart {
			select {
			case <-m.networkChanged:
			default:
			}
			if !m.waitForNetwork(ctx) {
				return
			}
		}
		lifetime := time.Since(startedAt)
		methodChanged := false
		if networkRestart {
			// The child was intentionally rebound to a new physical network.
			// Short-tunnel, method-rotation, and crash-backoff history belongs
			// to the old path; keep the chosen method but start a fresh cycle.
			attempt = 0
			methodRotations = 0
			m.shortTunnelCuts = 0
		} else if !startedAt.IsZero() && lifetime >= 5*time.Minute {
			attempt = 0
			methodRotations = 0
			m.shortTunnelCuts = 0
		} else if noGatewayTriggered && options.Way == "" {
			// Arman advances to the next automatic method immediately when
			// Aether reports that no gateway answered this method. Do not
			// spend three process exits retrying the same unusable method.
			if next := nextAutomaticWay(activeWay, options); next != "" {
				options.PreferredWay = next
				m.shortTunnelCuts = 0
				methodRotations++
				if methodRotations < len(startupWays(options)) {
					methodChanged = true
				} else {
					methodRotations = 0
					logx.Warn("Aether: all automatic methods had no usable gateway; restarting the method cycle with backoff")
				}
				logx.Warn("Aether: rotating automatic tunnel method after no usable gateway; next=%s", next)
			}
		} else if cutShort && options.Way == "" {
			if next := nextAutomaticWay(activeWay, options); next != "" {
				options.PreferredWay = next
				m.shortTunnelCuts = 0
				methodRotations++
				// Give every automatic method one turn before applying backoff.
				if methodRotations < len(startupWays(options)) {
					methodChanged = true
				} else {
					methodRotations = 0
					logx.Warn("Aether: all automatic methods had repeated short-lived tunnels; restarting the method cycle with backoff")
				}
				logx.Warn("Aether: rotating automatic tunnel method after repeated short-lived tunnels; next=%s", next)
			}
		} else if !startedAt.IsZero() && lifetime < time.Minute && options.Way == "" {
			// Keep the process-exit fallback for unexpected early child exits.
			m.shortTunnelCuts++
			if m.shortTunnelCuts >= 3 {
				if next := nextAutomaticWay(activeWay, options); next != "" {
					options.PreferredWay = next
					logx.Warn("Aether: rotating automatic tunnel method after three short-lived process exits; next=%s", next)
				}
				m.shortTunnelCuts = 0
			}
		}
		if networkRestart {
			// Skip the ordinary crash backoff for a physical-network change.
		} else if methodChanged {
			// Match Arman's immediate method rotation and reset its restart
			// backoff so the next method gets a fresh first attempt.
			attempt = -1
		} else {
			delay := m.restartDelay
			if delay == nil {
				delay = defaultRestartDelay
			}
			timer := time.NewTimer(delay(attempt))
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					<-timer.C
				}
				return
			case <-timer.C:
			case <-m.networkChanged:
				if !timer.Stop() {
					select { case <-timer.C: default: }
				}
				if !m.waitForNetwork(ctx) {
					return
				}
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		if _, err := m.Start(ctx, options); err != nil {
			logx.Warn("Aether supervisor restart failed attempt=%d err=%s", attempt+1, logx.Err(err))
			attempt++
			continue
		}
		attempt++
	}
}


 // SetNetworkAvailable informs the supervisor about the underlying physical
 // network. When offline, automatic restarts wait without penalizing a tunnel
 // method; reconnecting releases the wait immediately.
func (m *Manager) SetNetworkAvailable(available bool) {
	m.networkMu.Lock()
	changed := m.networkAvailable != available
	m.networkAvailable = available
	m.networkMu.Unlock()
	if changed {
		select {
		case m.networkChanged <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) waitForNetwork(ctx context.Context) bool {
	for {
		m.networkMu.Lock()
		available := m.networkAvailable
		changed := m.networkChanged
		m.networkMu.Unlock()
		if available {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-changed:
		}
	}
}

// Binary returns the executable owned by this manager. The desktop TUN excludes
// this process so its own gateway connections cannot loop back into the VPN.
func (m *Manager) Binary() string { return m.binary }

// Endpoint returns the active loopback SOCKS5 address, or empty when stopped.
func (m *Manager) Endpoint() string {
	return m.currentEndpoint()
}

// Running reports whether the child process is still owned by the manager.
func (m *Manager) Running() bool {
	// Start holds m.mu while waiting for the MASQUE/SOCKS readiness sequence.
	// Status and health checks must remain non-blocking during that window.
	return m.running.Load()
}

// Info returns the latest gateway and WARP exit details reported by Aether.
func (m *Manager) Info() Info {
	m.infoMu.Lock()
	defer m.infoMu.Unlock()
	return m.info
}

// TunnelReady reports whether Aether has logged its tunnel-ready event.
// A successful local SOCKS5 greeting alone is not considered sufficient.
func (m *Manager) TunnelReady() bool {
	return m.tunnelReady.Load()
}

// RestartAfterHealthFailure asks the lifetime supervisor to replace an Aether
// process whose data path repeatedly failed independent HTTPS health checks.
// It never starts a second child and returns false when no supervisor owns it.
func (m *Manager) RestartAfterHealthFailure() bool {
	return m.restartSupervisorChild("health-triggered")
}

// RestartForNetworkChange replaces the active Aether child after Android
// reports a new physical network. The old MASQUE session may remain alive
// while bound to the previous mobile-data network.
func (m *Manager) RestartForNetworkChange() bool {
	return m.restartSupervisorChild("network-change")
}

func (m *Manager) restartSupervisorChild(reason string) bool {
	m.mu.Lock()
	child := m.child
	active := m.supervisorActive
	if child == nil || !active {
		m.mu.Unlock()
		return false
	}
	if reason == "network-change" {
		m.networkRestarted.Store(true)
	}
	m.tunnelReady.Store(false)
	m.mu.Unlock()
	if err := child.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		if reason == "network-change" {
			m.networkRestarted.Store(false)
		}
		logx.Warn("Aether %s restart could not stop the process: %s", reason, logx.Err(err))
		return false
	}
	return true
}

// noteAetherLine tracks explicit Aether lifecycle events. Aether emits the
// SOCKS5 listener message only after establishing its MASQUE tunnel.
func (m *Manager) noteAetherLine(line string) {
	lower := strings.ToLower(line)
	m.infoMu.Lock()
	if i := strings.Index(lower, "using cloudflare edge "); i >= 0 {
		m.info.Gateway = strings.TrimSpace(line[i+len("using cloudflare edge "):])
	}
	if i := strings.Index(lower, "masque exit: "); i >= 0 {
		rest := strings.TrimSpace(line[i+len("masque exit: "):])
		if j := strings.Index(rest, ", "); j >= 0 {
			rest = rest[j+2:]
		}
		m.info.Exit = rest
		for _, part := range strings.Split(rest, ", ") {
			if _, colo, ok := strings.Cut(part, " via "); ok {
				m.info.Colo = strings.TrimSpace(colo)
			}
			if ms, ok := strings.CutSuffix(part, " to cloudflare"); ok {
				m.info.Latency = strings.TrimSpace(ms)
			}
		}
	}
	m.infoMu.Unlock()
	switch {
	case strings.Contains(lower, "socks5 server listening"):
		// Match Arman's lifetime measurement: the one-minute clock starts
		// when Aether has exposed its local SOCKS endpoint after tunnel setup.
		m.tunnelReady.Store(true)
		m.eventMu.Lock()
		m.tunnelUpAt = time.Now()
		m.eventMu.Unlock()
	case strings.Contains(lower, "using cloudflare edge"):
		// This only identifies the selected gateway. Aether emits it before
		// TLS, Connect-IP, and end-to-end data-plane validation; it is not a
		// readiness signal. Wait for the SOCKS listener event below.
	case strings.Contains(lower, "no usable masque gateway"):
		m.tunnelReady.Store(false)
		m.eventMu.Lock()
		ch := m.noGateway
		m.eventMu.Unlock()
		if ch != nil {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	case strings.Contains(lower, "tunnel ended"):
		m.tunnelReady.Store(false)
		m.noteTunnelEnded(time.Now())
	case strings.Contains(lower, "reconnecting"):
		m.tunnelReady.Store(false)
	}
}

// noteTunnelEnded mirrors Arman's cut-short rule: a tunnel ending within one
// minute of readiness (or before readiness) counts; three consecutive short
// endings ask the lifetime supervisor to rotate the automatic method.
func (m *Manager) noteTunnelEnded(now time.Time) bool {
	m.eventMu.Lock()
	defer m.eventMu.Unlock()
	if m.tunnelUpAt.IsZero() || now.Sub(m.tunnelUpAt) < time.Minute {
		m.shortTunnelEnds++
	} else {
		m.shortTunnelEnds = 0
	}
	m.tunnelUpAt = time.Time{}
	if m.shortTunnelEnds < 3 {
		return false
	}
	m.shortTunnelEnds = 0
	if m.shortTunnel != nil {
		select {
		case m.shortTunnel <- struct{}{}:
		default:
		}
	}
	return true
}

// waitTunnelReady gives an already-running Aether process a short chance
// to restore its MASQUE data path after a keepalive-triggered reconnect.
// The wait is cancellable and bounded; callers still fail closed if readiness
// does not return within the grace period.
func (m *Manager) waitTunnelReady(ctx context.Context, hold time.Duration) error {
	if m.TunnelReady() {
		return nil
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(hold)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return ErrTunnelNotReady
		case <-ticker.C:
			if m.TunnelReady() {
				return nil
			}
		}
	}
}

// DialContext opens a TCP connection through the running Aether SOCKS5
// endpoint. It never falls back to a direct connection: a stopped engine or
// unsupported network returns an error so callers can fail closed.
func (m *Manager) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("WARP SOCKS5 route supports TCP only, not %s", network)
	}
	endpoint := m.currentEndpoint()
	if endpoint == "" {
		return nil, ErrNotRunning
	}
	// Arman's WARP dialer gives a reconnecting tunnel a bounded grace
	// period before opening the SOCKS request. This bridges brief MASQUE
	// keepalive/reconnect gaps instead of failing every in-flight request
	// immediately. Unlike Arman's final best-effort dial, keep Vista fail
	// closed if the data path is still not ready after the grace period.
	if err := m.waitTunnelReady(ctx, 10*time.Second); err != nil {
		return nil, err
	}
	// Stop/restart can replace the loopback endpoint while this caller waits
	// for a reconnect. Do not dial a stale port just because the new tunnel
	// became ready in the meantime.
	if !m.endpointIsCurrent(endpoint) {
		return nil, ErrNotRunning
	}
	dialer, err := xproxy.SOCKS5("tcp", endpoint, nil, xproxy.Direct)
	if err != nil {
		return nil, fmt.Errorf("create WARP SOCKS5 dialer: %w", err)
	}
	contextDialer, ok := dialer.(xproxy.ContextDialer)
	if !ok {
		return nil, errors.New("WARP SOCKS5 dialer does not support context cancellation")
	}
	conn, err := contextDialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	// The tunnel can drop while the local SOCKS5 handshake is in flight.
	// Never hand a newly opened upstream connection to callers after Aether
	// has already announced that its MASQUE path is reconnecting.
	if !m.endpointIsCurrent(endpoint) {
		_ = conn.Close()
		return nil, ErrNotRunning
	}
	if !m.TunnelReady() {
		_ = conn.Close()
		return nil, ErrTunnelNotReady
	}
	return conn, nil
}

// endpointIsCurrent prevents a DialContext call that waited through a
// reconnect from using the previous process's loopback SOCKS address.
func (m *Manager) setEndpoint(endpoint string) {
	m.endpointMu.Lock()
	m.endpoint = endpoint
	m.endpointMu.Unlock()
}

func (m *Manager) currentEndpoint() string {
	m.endpointMu.RLock()
	defer m.endpointMu.RUnlock()
	return m.endpoint
}

func (m *Manager) endpointIsCurrent(endpoint string) bool {
	return endpoint != "" && m.currentEndpoint() == endpoint
}

func (m *Manager) validate() error {
	if strings.TrimSpace(m.binary) == "" || !filepath.IsAbs(m.binary) {
		return errors.New("WARP engine binary path must be absolute")
	}
	info, err := os.Stat(m.binary)
	if err != nil {
		return fmt.Errorf("inspect WARP engine binary: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("WARP engine binary is not a regular file")
	}
	if strings.TrimSpace(m.dataDir) == "" || !filepath.IsAbs(m.dataDir) {
		return errors.New("WARP data directory path must be absolute")
	}
	return nil
}

func validateUpstream(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "socks5" && u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("WARP upstream must be a socks5://, http://, or https:// proxy URL")
	}
	if u.Fragment != "" || strings.ContainsAny(raw, "\r\n\x00") {
		return "", errors.New("WARP upstream URL contains invalid characters")
	}
	return raw, nil
}

func reserveLoopbackEndpoint() (string, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		return "", err
	}
	return address, nil
}

func probeSOCKS5(ctx context.Context, endpoint string) error {
	conn, err := (&net.Dialer{Timeout: 500 * time.Millisecond}).DialContext(ctx, "tcp", endpoint)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	}
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	response := make([]byte, 2)
	if _, err := io.ReadFull(conn, response); err != nil {
		return err
	}
	if response[0] != 0x05 || response[1] != 0x00 {
		return errors.New("WARP endpoint did not accept the expected SOCKS5 no-auth greeting")
	}
	return nil
}

func (m *Manager) waitInitialTunnelReady(ctx context.Context, endpoint string, done <-chan error, noGateway <-chan struct{}) error {
	ticker := time.NewTicker(readinessInterval)
	defer ticker.Stop()
	for {
		if m.TunnelReady() {
			if err := m.probe(ctx, endpoint); err == nil {
				return nil
			}
		}
		select {
		case err := <-done:
			if err == nil {
				return errors.New("WARP process exited before establishing a MASQUE tunnel")
			}
			return fmt.Errorf("WARP process exited before establishing a MASQUE tunnel: %w", err)
		case <-noGateway:
			return errors.New("Aether found no usable MASQUE gateway")
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// startupWays keeps explicit user choices fixed. Auto tries the lightweight
// upstream sequence and avoids a duplicate plain attempt when custom SNI is set.
func startupWays(options Options) []string {
	if options.Way != "" {
		return []string{options.Way}
	}
	ways := []string{"sni", "plain", "fragment", "fragment-fine"}
	if options.SNI != "" {
		ways = []string{"sni", "fragment", "fragment-fine"}
	}
	if options.PreferredWay == "" {
		return ways
	}
	start := -1
	for i, way := range ways {
		if way == options.PreferredWay {
			start = i
			break
		}
	}
	if start <= 0 {
		return ways
	}
	ordered := append([]string(nil), ways[start:]...)
	return append(ordered, ways[:start]...)
}

// nextAutomaticWay rotates to the next supported automatic method after
// repeated short-lived tunnel failures. Explicit user-selected methods never
// rotate behind the user's back.
func nextAutomaticWay(current string, options Options) string {
	if options.Way != "" {
		return ""
	}
	ways := startupWays(Options{SNI: options.SNI})
	for i, way := range ways {
		if way == current {
			return ways[(i+1)%len(ways)]
		}
	}
	return ways[0]
}

func withoutEnv(env []string, keys ...string) []string {
	blocked := make(map[string]bool, len(keys))
	for _, key := range keys {
		blocked[key+"="] = true
	}
	out := make([]string, 0, len(env)+len(keys))
	for _, item := range env {
		keep := true
		for prefix := range blocked {
			if strings.HasPrefix(item, prefix) {
				keep = false
				break
			}
		}
		if keep {
			out = append(out, item)
		}
	}
	return out
}

// warpWay returns the built-in gateway transport tactic. Auto/empty keeps
// Aether's default behavior; explicit ways mirror the safe built-in choices
// used by the upstream Arman integration.
func warpWay(name string) ([]string, []string, error) {
	switch name {
	case "", "plain":
		return nil, nil, nil
	case "sni":
		return nil, []string{"AETHER_MASQUE_SNI=android.chat.openai.com"}, nil
	case "fragment":
		return []string{"--fragment", "--fragment-size", "100-200", "--fragment-delay", "1-3"}, []string{"AETHER_MASQUE_H2_FRAGMENT_SNI=1"}, nil
	case "fragment-fine":
		return []string{"--fragment"}, []string{"AETHER_MASQUE_H2_FRAGMENT_SNI=1"}, nil
	default:
		return nil, nil, fmt.Errorf("unsupported WARP connection way %q", name)
	}
}

// fingerprintEnvironment returns the pinned Aether TLS profile selected by
// the user. An empty fingerprint leaves Aether's own ClientHello unchanged.
func fingerprintEnvironment(name string) []string {
	switch name {
	case "chrome":
		return []string{
			"AETHER_TLS_CIPHERS=ALL:!aPSK:!ECDSA+SHA1:!3DES",
			"AETHER_TLS_GROUPS=X25519MLKEM768:X25519:P-256:P-384",
			"AETHER_TLS_SIGALGS=mldsa44:mldsa65:mldsa87:ecdsa_secp256r1_sha256:rsa_pss_rsae_sha256:rsa_pkcs1_sha256:ecdsa_secp384r1_sha384:rsa_pss_rsae_sha384:rsa_pkcs1_sha384:rsa_pss_rsae_sha512:rsa_pkcs1_sha512",
			"AETHER_TLS_CERT_COMPRESSION=brotli",
			"AETHER_TLS_ALPS=new",
			"AETHER_TLS_TRUST_ANCHORS=44947.2.1:44947.2.6:44947.2.13:44947.2.14:44947.2.15:44947.2.18:44947.2.19:44947.2.20:52580.200109.1.7:52580.200109.1.8:52580.200109.1.9:52580.200109.1.10:52580.200109.1.11:52580.200109.1.12:52580.200109.1.13:52580.200109.1.18:52580.200109.1.19:11129.9.1:11129.9.4:11129.9.5:11129.9.6:11129.9.7:11129.9.8:11129.9.10:11129.9.11:11129.9.12:11129.9.13:11129.9.15",
			"AETHER_TLS_SERVER_PADDING=6000",
			"AETHER_ENABLE_GREASE_SIGALGS=1",
			"AETHER_ENABLE_ECH_GREASE=1",
		}
	case "firefox":
		return []string{
			"AETHER_TLS13_CIPHERS=TLS_AES_128_GCM_SHA256:TLS_CHACHA20_POLY1305_SHA256:TLS_AES_256_GCM_SHA384",
			"AETHER_TLS_CIPHERS=ECDHE-ECDSA-AES128-GCM-SHA256:ECDHE-RSA-AES128-GCM-SHA256:ECDHE-ECDSA-CHACHA20-POLY1305:ECDHE-RSA-CHACHA20-POLY1305:ECDHE-ECDSA-AES256-GCM-SHA384:ECDHE-RSA-AES256-GCM-SHA384:ECDHE-ECDSA-AES256-SHA:ECDHE-ECDSA-AES128-SHA:ECDHE-RSA-AES128-SHA:ECDHE-RSA-AES256-SHA:AES128-GCM-SHA256:AES256-GCM-SHA384:AES128-SHA:AES256-SHA",
			"AETHER_TLS_GROUPS=X25519MLKEM768:X25519:P-256:P-384:P-521",
			"AETHER_TLS_KEY_SHARES=X25519MLKEM768:X25519:P-256",
			"AETHER_TLS_SIGALGS=ecdsa_secp256r1_sha256:ecdsa_secp384r1_sha384:ecdsa_secp521r1_sha512:rsa_pss_rsae_sha256:rsa_pss_rsae_sha384:rsa_pss_rsae_sha512:rsa_pkcs1_sha256:rsa_pkcs1_sha384:rsa_pkcs1_sha512:ecdsa_sha1:rsa_pkcs1_sha1",
			"AETHER_TLS_CERT_COMPRESSION=zlib:brotli:zstd",
			"AETHER_DISABLE_GREASE=1",
			"AETHER_ENABLE_ECH_GREASE=1",
			"AETHER_DISABLE_SESSION_TICKET=1",
			"AETHER_DISABLE_EXTENSION_PERMUTATION=1",
		}
	default:
		return nil
	}
}

// validateOptions rejects unsupported manual Aether settings before the child
// process is started. Config validation applies the same bounds to saved data.
func validSNIHost(s string) bool {
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
				r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func validateOptions(o Options) error {
	if o.SNI != "" && !validSNIHost(o.SNI) {
		return errors.New("WARP SNI must be a DNS host name such as chatgpt.com")
	}
	switch o.IP {
	case "", "v4", "v6", "both":
	default:
		return fmt.Errorf("unsupported WARP IP version %q", o.IP)
	}
	if o.Endpoint != "" {
		host, port, err := net.SplitHostPort(o.Endpoint)
		if err != nil || net.ParseIP(host) == nil {
			return errors.New("WARP endpoint must be an IP address and port")
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return errors.New("WARP endpoint port must be from 1 to 65535")
		}
	}
	if o.MTU != 0 && (o.MTU < 576 || o.MTU > 1500) {
		return fmt.Errorf("WARP MTU must be 0 or from 576 to 1500, not %d", o.MTU)
	}
	if o.Transport != "" && o.Transport != "h2" && o.Transport != "h3" {
		return fmt.Errorf("unsupported WARP transport %q", o.Transport)
	}
	switch o.Noize {
	case "", "off", "light", "firewall", "balanced", "gfw", "aggressive":
	default:
		return fmt.Errorf("unsupported WARP noize %q", o.Noize)
	}
	if o.Noize != "" && o.Transport != "h3" {
		return errors.New("WARP noize is only available with HTTP/3")
	}
	switch o.Fingerprint {
	case "", "chrome", "firefox":
	default:
		return fmt.Errorf("unsupported WARP TLS fingerprint %q", o.Fingerprint)
	}
	switch o.Way {
	case "", "sni", "plain", "fragment", "fragment-fine":
	default:
		return fmt.Errorf("unsupported WARP connection way %q", o.Way)
	}
	return nil
}


// writePreferredGateways seeds Aether's own last-connection file with a
// bounded list of previously successful Cloudflare gateway IP endpoints.
// Aether will try these before scanning for new gateways.
func readAetherGatewayMetadata(dir string) (profile, carrier string) {
	raw, err := os.ReadFile(filepath.Join(dir, "aether-masque-lastconn.toml"))
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		decoded, err := strconv.Unquote(strings.TrimSpace(value))
		if err != nil {
			continue
		}
		switch strings.TrimSpace(key) {
		case "profile":
			profile = decoded
		case "carrier":
			carrier = decoded
		}
	}
	return profile, carrier
}

func writePreferredGateways(dir string, gateways []string, profile, carrier string) error {
	valid := make([]string, 0, min(len(gateways), 8))
	seen := make(map[string]struct{})
	for _, gateway := range gateways {
		host, port, err := net.SplitHostPort(strings.TrimSpace(gateway))
		if err != nil || net.ParseIP(host) == nil {
			continue
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			continue
		}
		canonical := net.JoinHostPort(net.ParseIP(host).String(), strconv.Itoa(n))
		if _, ok := seen[canonical]; ok {
			continue
		}
		seen[canonical] = struct{}{}
		valid = append(valid, canonical)
		if len(valid) == 8 {
			break
		}
	}
	if len(valid) == 0 {
		// Match Arman's NetworkStart: when this operator has no remembered
		// gateways, leave Aether's own last successful gateway/profile intact.
		// Aether will try it first and scan afresh if it no longer works.
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "peer = %q\n", valid[0])
	if profile != "" {
		fmt.Fprintf(&b, "profile = %q\n", profile)
	}
	if carrier != "" {
		fmt.Fprintf(&b, "carrier = %q\n", carrier)
	}
	b.WriteString("recent = [\n")
	for _, gateway := range valid {
		fmt.Fprintf(&b, "    %q,\n", gateway)
	}
	b.WriteString("]\n")
	return securefile.WritePrivate(filepath.Join(dir, "aether-masque-lastconn.toml"), []byte(b.String()))
}
