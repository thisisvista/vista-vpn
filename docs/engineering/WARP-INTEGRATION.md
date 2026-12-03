# WARP / Aether integration plan

Status: design and compatibility review; no WARP runtime code is enabled yet.

## Existing Vista behavior to preserve

- The current Mozilla proxy, server selection, account/pass handling, quota tracking, and connection lifecycle remain the primary path.
- Existing direct server failover and H1/H2/H3 transport selection remain intact.
- Existing Guardian recovery remains the only Guardian implementation; do not duplicate it.
- A user-configured upstream proxy takes precedence over automatic WARP fallback.
- Existing package IDs, Android signing identity, app data, and upgrade path must not change.

## Engine and distribution

Use the separately executed Aether engine as a loopback-only SOCKS5 upstream. Do not expose its unauthenticated SOCKS5 listener beyond 127.0.0.1.

The reference engine release used by Arman's build is `arman-org/Aether`, tag `arman-v2.4.0-1`. Its release archives are checksum-pinned in the reference workflow. Vista must independently pin every adopted archive by SHA-256 and fail closed on a mismatch. Do not download a floating `latest` binary in release builds.

Aether is licensed AGPL-3.0; Vista is GPL-3.0. Before redistributing the engine, retain its license and notices, provide the corresponding source and build instructions required by its license, and keep the exact source revision associated with every shipped binary. Do not copy Arman's wrapper code wholesale; implement and test a Vista-native adapter.

The reference build provides Android arm64-v8a, armeabi-v7a and x86_64; Linux arm64 and x86_64; macOS arm64 and x86_64; and Windows x86_64 archives. A platform is not considered supported in Vista until its engine is packaged, the app/core builds, and runtime tests pass on that target.

## Runtime architecture

1. A Vista-owned Go package resolves the engine path, starts/stops the child process, keeps its identity in a private per-install data directory, captures sanitized status, and verifies that the local SOCKS5 listener is ready.
2. The daemon owns the engine lifecycle. It must stop/restart it on shutdown and network changes, and must not leave orphan child processes.
3. The core's existing upstream-proxy abstraction is used to route the Mozilla connection through the local SOCKS5 listener. No app traffic should bypass the configured routing policy.
4. The dashboard API exposes availability, mode, readiness, last error, and sanitized diagnostics. Never expose identity files, tokens, proxy credentials, or raw secrets.
5. The Flutter settings UI is a small mode selector and status view; it must not duplicate engine or routing logic.

## Modes and safety semantics

- **Fallback (default/off unless enabled):** try the existing direct route first; only start WARP after a bounded direct-connect delay and use it after direct failure. Return to direct when the network changes or direct succeeds again.
- **Always:** use WARP as the upstream to Mozilla from the start. This is not the same as routing all device traffic directly through Cloudflare.
- **WARP Only:** use the WARP SOCKS5 tunnel as the exit without the Mozilla proxy. This has different privacy, location, quota and protocol behavior and must be clearly labelled.
- WARP is not assumed to be faster. Keep direct mode available and do not silently force WARP when it worsens latency.
- The current reference SOCKS5 path is TCP-oriented. UDP behavior must be explicitly tested and must fail closed in WARP Only rather than silently leaking traffic outside the selected route.
- When WARP is used as a TCP upstream, validate compatibility with the selected Mozilla transport; do not silently claim H3/QUIC is carried through a TCP-only SOCKS5 path.

## Implementation and test sequence

1. Pin and verify engine release assets, include license/source notices, and add per-platform build packaging.
2. Implement the Vista-native process manager with unit tests for start, readiness, timeout, restart, stop, private identity storage, and redaction.
3. Add daemon configuration/API and route only the intended upstream connections through SOCKS5.
4. Add Fallback, Always, and WARP Only state transitions with tests for direct success, direct failure, WARP failure, network changes, shutdown, user upstream precedence, and UDP handling.
5. Add a minimal Settings/status UI and diagnostics.
6. Run Go tests, Flutter tests/analyze, signed Android builds for each ABI, and runtime tests on physical Android devices and each desktop OS before declaring platform support.

## Explicit non-goals

- Do not replace Vista's Mozilla core or current server failover.
- Do not remove H1/H2/H3, Guardian, account handling, routing, kill switch, or existing settings.
- Do not promise that WARP always improves speed or works on every operator.
- Do not ship an ABI/platform merely because an upstream archive exists.
