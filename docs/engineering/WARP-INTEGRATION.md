# WARP / Aether integration plan

Status (2026-12-04): Aether process manager, Android sidecar packaging, WARP Always, and Direct-first WARP Fallback routing are implemented on the draft PR #35 branch. Current-head Core tests and signed Android packaging/signature checks passed in CI run #47319381986. Desktop TUN protocol 4 now supports live UDP-port-range updates, with protocol 3 compatibility retained. Physical-device runtime validation and desktop runtime validation remain incomplete. A sanitized live WARP readiness/error state is now exposed in the dashboard status API and Android Settings; raw engine logs and a dedicated WARP test/diagnostics screen are not exposed. WARP Only remains intentionally unavailable. Do not treat this branch as release-ready.

## Existing Vista behavior to preserve

- The current Mozilla proxy, server selection, account/pass handling, quota tracking, and connection lifecycle remain the primary path.
- Existing direct server failover and H1/H2/H3 transport selection remain intact.
- Existing Guardian recovery remains the only Guardian implementation; do not duplicate it.
- A user-configured upstream proxy takes precedence over automatic WARP fallback.
- Existing package IDs, Android signing identity, app data, and upgrade path must not change.

## Engine and distribution

Use the separately executed Aether engine as a loopback-only SOCKS5 upstream. Do not expose its unauthenticated SOCKS5 listener beyond 127.0.0.1.

The reference engine release used by Arman's build is `arman-org/Aether`, tag `arman-v2.4.0-1` (source commit `f129cc45ae1a190ea3546d4a571a3db4a52babfe`). GitHub's release API publishes SHA-256 digests for the assets. The values below are recorded from that immutable release and must be checked again against the downloaded archive before packaging; a mismatch must fail the build.

| Target | Archive | SHA-256 |
| --- | --- | --- |
| Android arm64-v8a | `aether-android-arm64-v8a.tar.gz` | `abf96a03b09835538d934de05ce3eda42535f2b0a7441b8f99bc0ad7c854d934` |
| Android armeabi-v7a | `aether-android-armeabi-v7a.tar.gz` | `6c74401549f53b0772833d55dfd05f8a079ceb72ccf5c951aede10d9ae6bcddc` |
| Android x86_64 | `aether-android-x86_64.tar.gz` | `b8aa6a0ab206b9f3d6c06a37cd1b7bdf2c1e597e7c30305ec5dcf11dc52fd6b0` |
| Linux arm64 | `aether-linux-arm64.tar.gz` | `c1694ebb41d4aca473a3a3679ca8706447372f198cec3604c0aaf620954d7de8` |
| Linux x86_64 | `aether-linux-x86_64.tar.gz` | `51df66f794f33f46b5e48b4938957e5cafd2b773f1c446c7147f2d0a7dcfa12b` |
| macOS arm64 | `aether-macos-arm64.tar.gz` | `8a0468cc52abd15d39a5b5b2b23e813e9b751eeba61874412f74860ce1807740` |
| macOS x86_64 | `aether-macos-x86_64.tar.gz` | `959e471960416628d1502446cb728aa00b471b933d924d41bcd6624ce4a6d54d` |
| Windows x86_64 | `aether-windows-x86_64.zip` | `d42beba0c14684b469ddb55dd7d79ec4b4dd93de6ad07f8120b5fc2565c881db` |

These are upstream release digests, not yet a Vista packaging approval. Vista must still verify the bytes independently, retain the exact source revision and notices, and must not download a floating `latest` binary in release builds.

Aether is licensed AGPL-3.0; Vista is GPL-3.0. Before redistributing the engine, retain its license and notices, provide the corresponding source and build instructions required by its license, and keep the exact source revision associated with every shipped binary. Do not copy Arman's wrapper code wholesale; implement and test a Vista-native adapter.

The reference build provides Android arm64-v8a, armeabi-v7a and x86_64; Linux arm64 and x86_64; macOS arm64 and x86_64; and Windows x86_64 archives. A platform is not considered supported in Vista until its engine is packaged, the app/core builds, and runtime tests pass on that target.

## Runtime architecture

1. `core/internal/warp` contains the Aether process manager: it starts/stops one child, stores identity/config under a private per-install directory, binds SOCKS5 to loopback, and checks the SOCKS5 no-auth greeting before reporting ready. It passes upstream credentials via `AETHER_UPSTREAM` rather than argv and selects H2 when a TCP upstream is configured.
2. The daemon owns the engine lifecycle. It must stop/restart it on shutdown and network changes, and must not leave orphan child processes.
3. Vista already has a user-configured SOCKS5 upstream (`Network.UpstreamProxy`) wired through the process-wide resolver. The controller-scoped `UpstreamDialer` now routes Mozilla H1/H2 sessions and CONNECT-UDP-over-H2 through Aether for WARP Always, without changing Guardian/control-plane routing. `warp.Manager.DialContext` is TCP-only and fails closed when stopped or asked for UDP. H3 is disabled for this TCP-only WARP path. The user's configured upstream is passed to Aether through `AETHER_UPSTREAM`; conversion and validation tests cover credentials and IPv6. Startup/reconnect and shutdown are wired into the engine lifecycle and synchronized against concurrent shutdown.
4. Android uses automatic Direct-first WARP Fallback by default; the Settings page shows live status without requiring a mode selection. WARP Always remains an internal/advanced configuration only. Fallback prewarms Aether while trying Direct, switches to the scoped WARP TCP route after direct session/rebuild failure, and resets to Direct-first on network reconnect. The shared route selector covers Mozilla TCP sessions and CONNECT-UDP-over-H2; the active Aether SOCKS5 UDP association carries proxied UDP ports outside Mozilla's normal allowlist. A sanitized readiness/error state is exposed in the dashboard status API and Android Settings. It reports idle, starting, ready, active, or error without exposing identity files, tokens, proxy credentials, or raw engine logs. A dedicated WARP test/diagnostics screen remains outstanding.

## Modes and safety semantics

- **Fallback (automatic by default):** try the existing direct route first while Aether prewarms; switch new/rebuilt Mozilla sessions to WARP after direct connection failure. Network reconnect resets the route to Direct-first. The shared route selector is used by Mozilla TCP and CONNECT-UDP-over-H2.
- **Always:** use WARP as the upstream to Mozilla from the start. This is not the same as routing all device traffic directly through Cloudflare.
- **WARP Only:** use the WARP SOCKS5 tunnel as the exit without the Mozilla proxy. This has different privacy, location, quota and protocol behavior and must be clearly labelled.
- WARP is not assumed to be faster. Keep Direct as the first attempt and activate WARP automatically only after direct connection failure.
- Aether exposes a loopback SOCKS5 endpoint for TCP and UDP ASSOCIATE. Vista uses its UDP association for proxied UDP ports outside Mozilla's standard UDP allowlist while the scoped WARP route is active; normal Mozilla CONNECT-UDP remains available for supported ports. Direct routing rules remain direct by design. This is not app-wide WARP Only routing.
- When WARP is used as a TCP upstream, validate compatibility with the selected Mozilla transport; do not silently claim H3/QUIC is carried through a TCP-only SOCKS5 path.

## Implementation and test sequence

1. Pin and verify engine release assets, include license/source notices, and add per-platform build packaging.
2. Finish and validate the process manager with CI tests for start, readiness, timeout, restart, stop, private identity storage, and secret handling; then add the pinned engine packaging.
3. Completed on PR #35: wire the scoped dialer into daemon lifecycle and controller creation; pass the configured upstream into Aether; keep Guardian/control-plane traffic on its existing route; synchronize sidecar startup and shutdown.
4. Completed on PR #35: expose sanitized WARP readiness/error state through the dashboard status API and Android Settings. Desktop TUN protocol 4 live UDP-port-range updates are implemented and covered by CI; protocol 3 services retain their startup UDP-port list and do not receive live-update messages. If/when Aether is packaged for desktop, exclude its process from the desktop TUN to prevent routing loops. Keep WARP Only hidden until app-wide TCP/UDP routing can be guaranteed fail-closed.
5. Run Go tests, Flutter tests/analyze, signed Android builds for each ABI, and runtime tests on physical Android devices and each desktop OS before declaring platform support.

## Explicit non-goals

- Do not replace Vista's Mozilla core or current server failover.
- Do not remove H1/H2/H3, Guardian, account handling, routing, kill switch, or existing settings.
- Do not promise that WARP always improves speed or works on every operator.
- Do not ship an ABI/platform merely because an upstream archive exists.


## Routing audit: TCP, UDP, and fail-closed requirements (2026-12-03)

The current proxy code has three materially different egress paths; WARP integration must account for all of them rather than only changing the TCP dialer:

- **Mozilla TCP sessions (H1/H2):** H1 and H2 establish TLS to the Mozilla proxy through `dialUpstreamTLSFor` / `dialUpstreamTLS`, which currently call the process-wide `dialUpstream` resolver path. A per-controller scoped TCP dialer can be injected through the TLS handshake path without changing the global resolver. It must also be used for session rebuilds and server failover, not just the first connection.
- **Mozilla UDP tunnels:** `Controller.OpenUDP` opens CONNECT-UDP streams over a separate HTTP/2 TCP connection (`dialUDPH2` → `dialUpstreamTLS`). This means the UDP payload can travel inside the WARP SOCKS5 TCP upstream when that scoped dialer is used; it is not raw UDP from the device to Mozilla. The UDP connection cache/reset lifecycle must use the same scoped dialer as the TCP sessions.
- **Direct UDP and DNS:** `RoutedOpener.OpenUDP` sends destinations classified as `routing.Direct` through a raw UDP dial. DNS port 53 is answered via the existing DNS exchange path (DoH through the proxy) when configured. Other proxied UDP ports use the CONNECT-UDP mechanism above. WARP Only must not leave the `routing.Direct` branch available for ordinary traffic: force those destinations through WARP or block them, and ensure the fallback path cannot silently choose the raw UDP dialer.
- **HTTP/3:** `newH3ProxySession` resolves the Mozilla host and calls `egress.ListenUDP` followed by QUIC directly. It bypasses the TCP dialer entirely. Any WARP mode that relies on Aether's TCP SOCKS5 listener must disable H3 at configuration validation time, including reconnect/fallback paths; it must not report H3 as protected by WARP.

Required tests before enabling a mode: (1) a fake scoped SOCKS5 dialer observes all Mozilla H1/H2 and CONNECT-UDP TCP connections; (2) Guardian/control-plane and the process-wide user upstream remain unchanged; (3) WARP Only never invokes raw direct TCP or UDP egress for app traffic; (4) unsupported UDP is blocked rather than leaked; (5) H3 is rejected/disabled whenever the WARP TCP route is active; and (6) network-change, session rebuild, and server-failover paths retain the scoped dialer.


### Android sidecar path handoff (implemented)

The Android host now resolves `libaether.so` only from `ApplicationInfo.nativeLibraryDir` and passes its absolute path to the gomobile core through `mobile.Mobile.setAetherBinaryPath` before starting the daemon. The mobile entry point forwards this optional runtime-only value to `service.NewDaemonWithAetherBinaryPath`; desktop callers continue using `NewDaemon` unchanged. The path is not written to `config.json` or shared storage. This establishes packaging-to-core path discovery only: it does not start Aether, select a WARP mode, or route traffic yet.


Android packaging detail: the manifest explicitly enables `android:extractNativeLibs="true"`. Aether is an executable sidecar, so it must exist as a real app-private filesystem file; loading it from an unextracted APK entry is not sufficient. The Android host resolves it from `nativeLibraryDir` and passes the path to the core.
