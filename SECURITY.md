# Security policy: Art Download Manager (ADM)

## Reporting a vulnerability

Please **do not open a public issue** for security problems. Use GitHub's private reporting instead:
*Security → Report a vulnerability* on the repository page. Include steps to reproduce, the impact, and the
version or commit. You should get an answer within a week.

## Supported versions

Only the latest release gets security fixes.

## What we care about most

ADM runs a local server and talks to untrusted peers, so these are in scope:

- **The local API** (`127.0.0.1:6801`): a web page, another site or a DNS-rebinding attack making ADM download,
  open or delete anything, or reading the download list. Protections: Host-header check, extension-origin check
  plus a one-time user approval for each extension, a per-run token for the app window, JSON-only bodies, and a
  strict Content-Security-Policy on the app window.
- **Untrusted input:** `.torrent` files, magnet links, BitTorrent and DHT messages, HLS playlists, DASH
  manifests, HTTP headers and file names. Size limits, path traversal (`..`, absolute paths, drive letters,
  reserved device names), memory exhaustion, crashes.
- **The browser extension:** messages from web pages reaching privileged code, and leaking cookies to the wrong
  site.

Out of scope: problems that need an attacker already running code as the user on the same PC, and the
SmartScreen warning on unsigned builds.

## Hardening notes

- Cookies captured by the extension are stored only in the local download list (`%APPDATA%\ADM\downloads.json`)
  so interrupted downloads can resume. They are never shown in the app window or sent anywhere except to the
  site they came from.
- BitTorrent shows your IP address to the peers you connect to; that is how the protocol works. Users who need
  privacy should turn P2P off or use a VPN.
