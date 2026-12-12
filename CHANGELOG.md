# Changelog

All notable changes to Art Download Manager (ADM). The format follows [Keep a Changelog](https://keepachangelog.com/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [2.2.0] - 2026-12-12
### Added
- **Windows installer** (`ADM-Setup-2.2.0.exe`): installs per user without an administrator prompt, adds a Start menu
  entry and an uninstaller in Settings → Apps, and optionally starts ADM with Windows (minimised to the
  notification area) and adds a desktop shortcut. Updating closes a running ADM cleanly first. The portable
  `ADM.exe` is still published.
- `ADM.exe --quit` closes a running copy after saving (used by the installer).
- Search box in the app window (Ctrl+F), and a *Match Windows* theme that follows the system light/dark setting
  (the new default).
### Fixed
- Video hosts that play HLS inside an embedded player on another domain (for example LuluStream) showed no media in
  the extension. The extension re-checked each playlist without the page's Referer; hosts that only serve their
  own players refused that check, and the stream was dropped. Such streams are now kept and checked by ADM with
  the page's own headers.
- The extension recognises playlists whose address has `.m3u8` or `.mpd` mid-path or in the query, and playlists
  under another name (such as `master.txt` sent as plain text) once their content is confirmed.
- A page changing its address in place (history.pushState or a #hash, common in players and ad scripts) no longer
  clears the list of media the player had already loaded; only a real page load does.
- A quality list from a master playlist no longer also shows its variant playlists as separate entries.
### Changed
- Redesigned app window: command bar with the main actions, icon sidebar, roomier list, and a live bar in each
  running download that shows the parts each connection is fetching.
- Smoother app window: it only redraws what changed, polls less often when nothing is running, and refreshes at
  once after an action. The server answers "nothing changed" with a tiny reply.
- Faster downloads start: the connection used to check a link is reused for the first piece, and connections are
  shared between downloads from the same server. Disk writes no longer hold up the other connections of a download,
  and reads/writes use larger blocks.
- The ffmpeg lookup is cached (it ran on every window refresh). The download list is written to disk every 3 seconds
  during downloads instead of every second.
- ADM saves its state when Windows signs out or shuts down.
- Browser extension 1.2.0: hands downloads to ADM with one request instead of up to four, and takes over browser
  downloads straight away when ADM is known to be running; checks several video streams at once; keeps the media
  list in memory; pages and frames no longer wake the extension or contact ADM when they load; looks for new video
  players at most every 400 ms instead of on every page change. Refreshed popup with dark mode.

## [2.1.1] - 2026-12-06
### Added
- **Feedback** link in the app's status bar and in the extension popup. It opens the GitHub issue chooser.
### Changed
- The repository moved to `github.com/aranganrishikesh/art-download-manager`, and the Go module path changed to match.
  Old GitHub links redirect.

## [2.1.0] - 2026-12-05
### Added
- Peer-to-peer downloads (BitTorrent): magnet links and `.torrent` files from the browser, from Add URL, or from
  disk; DHT, HTTP and UDP trackers, metadata exchange for magnets, piece verification, seeding with a ratio limit.
- **Share (P2P)**: make a magnet link for any file or folder and share it from your PC. ADM never deletes the
  original.
- Options → P2P: on/off, port, peers, speed limits, DHT, seeding, trackers for shares.
- The extension sends `magnet:` links to ADM; `.torrent` added to the file types it takes over.
- Open-source project files: MIT license, contributing guide, security policy, CI and release workflows.
### Changed
- The project is now called **Art Download Manager** (ADM for short): app, window titles, Windows file
  properties, browser extension and docs. The program is still `ADM.exe` and keeps its settings in `%APPDATA%\ADM`.
- Go module path is `github.com/Sidg99/art-download-manager`.
- Repository layout: `cmd/adm`, `internal/bt`, `ui`, `extension` (one copy, embedded into the exe).
- Downloads that would get the same file name now get a unique one before they start.

## [2.0.0] - 2026-12-05
### Changed
- Desktop app rewritten as a native Go program (single exe, standard library only) with a notification-area icon
  and an app-mode window. Replaces the Python/Tkinter client, whose launcher scripts were flagged by antivirus.
- Removed clipboard watching and "start with Windows", both of which antivirus tools treat as suspicious in
  unsigned apps.

## [1.0.0] - 2026-12-05
### Added
- First version: multi-connection downloads with dynamic segmentation and resume; HLS and DASH video downloads;
  browser extension with download takeover, video panel and context menus; queue, scheduler, speed limiter.
