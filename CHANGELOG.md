# Changelog

All notable changes to Art Download Manager (ADM). The format follows [Keep a Changelog](https://keepachangelog.com/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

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
