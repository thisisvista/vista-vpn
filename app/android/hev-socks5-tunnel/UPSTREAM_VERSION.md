# Hev SOCKS5 Tunnel source

This directory vendors the upstream Hev SOCKS5 Tunnel **2.21.0** source.

- Upstream tag: https://github.com/heiher/hev-socks5-tunnel/tree/2.21.0
- Upstream commit: `74a76b9eca60f34b72f333f8664d353a0c9adf20`
- Hev SOCKS5 Core: `d9c3901151692cd890f4a441f84d7c9cdb84540a`
- Hev Task System: `9d9ecaeda89b063111def23cce37c4737a5c177d`
- lwIP: `8115cd6150ab32500db3d4d8bd8ad7ec6648534c`

The source and headers under `src/`, `third-part/hev-task-system/`, and
`third-part/lwip/src/` are synchronized with the upstream 2.21.0 tag.
Vista-specific Android integration and build files outside those source
areas are preserved.
