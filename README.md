<p align="center"><img src="ui/icon.png" width="96" alt="Art Download Manager"></p>

<h1 align="center">Art Download Manager (ADM)</h1>

<p align="center">
Fast, resumable downloads with multiple connections, a browser extension that grabs the videos you watch, and built-in
peer-to-peer (BitTorrent).<br>
A single small <code>.exe</code> for Windows, written in Go with no third-party dependencies. Open source under the MIT license.
</p>

<p align="center">
<a href="https://github.com/aranganrishikesh/art-download-manager/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/aranganrishikesh/art-download-manager"></a>
<a href="https://github.com/aranganrishikesh/art-download-manager/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/aranganrishikesh/art-download-manager/actions/workflows/ci.yml/badge.svg"></a>
<a href="LICENSE"><img alt="MIT license" src="https://img.shields.io/badge/license-MIT-blue"></a>
<a href="https://github.com/aranganrishikesh/art-download-manager/releases"><img alt="Downloads" src="https://img.shields.io/github/downloads/aranganrishikesh/art-download-manager/total"></a>
</p>

<p align="center"><img src="docs/screenshots/main-window.png" width="820" alt="Art Download Manager main window"></p>

## Features

**Faster, more reliable downloads**
- Splits a file into pieces and downloads them over up to 32 connections at once (*dynamic segmentation*: when a
  connection frees up, the biggest remaining piece is split again, so no slow tail holds the file back).
- Pause and resume at any time, even after closing ADM, a crash or a lost connection.
- Queue, scheduler (start/stop at set times, sleep or shut down when done), speed limiter, categories, dark theme.

**Video grabber (browser extension for Edge, Chrome, Brave, Opera)**
- A *Download this video* button over video players, and a list of what the page plays in the toolbar popup.
- Progressive files (MP4, WebM, MKV, MP3…), **HLS** (`.m3u8`, every quality, AES-128 encrypted segments, live
  streams) and **MPEG-DASH** (`.mpd`, separate audio and video, merged with ffmpeg).
- Takes over browser downloads of the file types you choose, plus *Download with ADM* and *Download all links* in
  the right-click menu. Your cookies and referrer are passed on, so downloads behind your own login still work.
- DRM-protected video (Widevine, PlayReady, FairPlay) is detected and **not** downloaded. See [docs/LEGAL.md](docs/LEGAL.md).

**Peer-to-peer (BitTorrent)**
- Open magnet links and `.torrent` files (clicked in the browser, pasted, or opened from disk).
- **Share** a file or folder with one click: ADM gives you a magnet link that works in ADM, qBittorrent, Transmission
  or any BitTorrent app.
- DHT (no tracker needed), HTTP and UDP trackers, metadata exchange for magnets, piece verification, seeding with
  a ratio limit, separate P2P speed limits. Turn it off completely in Options → P2P.

## Install

1. Download **ADM-Setup-x.y.z.exe** from the [Releases](../../releases) page and run it (Windows 10/11, 64-bit).
   It installs for your account only, so there is **no administrator prompt**. You get a Start menu entry, an entry
   in *Settings → Apps* to uninstall it, and (optional, on by default) *Start with Windows*, which keeps ADM ready in
   the notification area so your browser can always hand it downloads. Prefer no install? `ADM.exe` on the same
   page is the portable version.
2. Connect your browser: in ADM click **Browser → Save extension folder**, then in `edge://extensions` or
   `chrome://extensions` turn on *Developer mode*, click **Load unpacked** and pick that folder. ADM asks once whether
   to allow it.
3. Optional: put [ffmpeg.exe](https://ffmpeg.org/download.html) next to ADM.exe (the install folder is
   `%LOCALAPPDATA%\Programs\Art Download Manager`) to merge separate audio and video into one `.mp4`.

> **Windows SmartScreen.** Release builds are not code-signed yet, so Windows shows *Windows protected your PC* when
> you run the downloaded setup (**More info → Run anyway**). This happens once, for the setup only: the installed
> ADM starts normally from then on. Windows Firewall asks once whether ADM may use the network the first time you
> use peer-to-peer. Every release lists its SHA-256 checksum, and you can build it yourself (below).

## Build from source

```sh
git clone https://github.com/aranganrishikesh/art-download-manager.git
cd art-download-manager
```

Requires [Go](https://go.dev/dl/) 1.24 or newer. There are no other dependencies.

```sh
go build -trimpath -ldflags "-H=windowsgui" -o ADM.exe ./cmd/adm     # on Windows
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H=windowsgui" -o ADM.exe ./cmd/adm   # from Linux/macOS
go build -o adm ./cmd/adm      # Linux/macOS build for development (no tray icon; opens the window in your browser)
```

Build the installer with `make installer` (needs [NSIS](https://nsis.sourceforge.io/): `apt install nsis` on
Linux, or `makensis` on Windows). It writes `dist/ADM-Setup-<version>.exe`.

The icon, version information and manifest come from `cmd/adm/rsrc_windows_amd64.syso`, generated from
`cmd/adm/winres/` (see [CONTRIBUTING.md](CONTRIBUTING.md)).

## Tests

```sh
go test -race ./...                              # engine, video streams, BitTorrent swarms, local API security
go build -o /tmp/adm ./cmd/adm && python tests/e2e/test_e2e.py /tmp/adm   # real Chromium + extension + two ADMs
python tests/e2e/test_embed_hls.py /tmp/adm      # video hosts that play HLS in an embed iframe (hotlink-protected CDN)
```

The end-to-end test needs `pip install playwright && playwright install chromium` and ffmpeg.

## Project layout

```
cmd/adm/          the desktop app: download engine, HLS/DASH, queue, local API, Windows tray integration
internal/bt/      BitTorrent: bencode, .torrent/magnet, trackers, DHT, peer protocol, seeding
ui/               the app window (HTML/CSS/JS, embedded in the exe)
installer/        the Windows installer (NSIS script)
extension/        the browser extension (Manifest V3, embedded in the exe too)
tests/e2e/        end-to-end test with a real browser
docs/             architecture, P2P, legal notes, screenshots
```

How the pieces fit together is described in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md), and the peer-to-peer
design in [docs/P2P.md](docs/P2P.md).

## Use it responsibly

ADM is a general-purpose tool, like a web browser or a BitTorrent client. Download and share only what you have
the right to: your own files, free or Creative-Commons media, or content whose owner allows it. ADM will not break
DRM. Read [docs/LEGAL.md](docs/LEGAL.md) before you publish builds or browser-store listings.

Art Download Manager is an independent project. It is not affiliated with, or endorsed by, the makers of any other download manager.

## Feedback and help

- **Found a bug or want a feature?** Click **Feedback** in ADM's status bar or the extension popup, or open an
  [issue](https://github.com/aranganrishikesh/art-download-manager/issues/new/choose).
- **Questions, ideas and show-and-tell:** [Discussions](https://github.com/aranganrishikesh/art-download-manager/discussions).
- If ADM saves you time, a ⭐ on GitHub helps other people find it.

## Contributing

Bug reports, ideas and pull requests are welcome. Issues labelled
[`good first issue`](https://github.com/aranganrishikesh/art-download-manager/labels/good%20first%20issue) are a
good place to start. Start with [CONTRIBUTING.md](CONTRIBUTING.md). Please follow the
[Code of Conduct](CODE_OF_CONDUCT.md), and report security problems privately as described in [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE)
