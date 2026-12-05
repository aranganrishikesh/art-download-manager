# Architecture of Art Download Manager (ADM)

```
 Browser (Edge/Chrome)                         ADM.exe (Go, standard library only)
┌───────────────────────────┐   HTTP on      ┌───────────────────────────────────────────────┐
│ extension/                │   127.0.0.1    │ server.go   local API + app window files       │
│  background.js  ──────────┼──────────────► │  /ping /config /hello /add /batch /probe /show │  ← extension API
│   · download takeover     │   :6801        │  /api/*  (token)        /ui/* (embedded)       │  ← app window
│   · media sniffer         │                ├───────────────────────────────────────────────┤
│   · context menus         │                │ manager.go  list, queue, scheduler, storage    │
│  content.js               │                │   engine.go    HTTP: dynamic segmentation      │
│   · video panel (shadow)  │                │   streams.go   HLS / DASH, AES-128, ffmpeg mux │
│   · magnet links          │                │   torrent.go   P2P tasks, sharing             │
└───────────────────────────┘                ├───────────────────────────────────────────────┤
 App window = Edge/Chrome in app mode ─────► │ internal/bt  BitTorrent (trackers, DHT, peers) │
 (ui/: HTML/CSS/JS, per-run token)           │ platform_windows.go  tray, dialogs, Explorer   │
                                             └───────────────────────────────────────────────┘
```

## Processes and windows

ADM.exe is one process. It runs the local server, the downloads and the notification-area (tray) icon. Its
windows are its own embedded web pages opened in **Microsoft Edge (or Chrome) app mode** with a private profile
(`--app=… --user-data-dir=%LOCALAPPDATA%\ADM\window`), so they look like normal desktop windows. Closing a window
does not stop ADM. The Windows code uses only standard Win32 calls (`Shell_NotifyIconW`, `MessageBoxW`,
`SHBrowseForFolderW`, `GetOpenFileNameW`, `ShellExecuteW`) through Go's `syscall` package, with no cgo.

On Linux and macOS, `platform_other.go` stubs these out and the window opens in the default browser. This is
used for development and CI.

## Local API security

| caller | allowed endpoints | how it is checked |
| --- | --- | --- |
| anything | `GET /ping`, `GET /config`, `/ui/*` files | `Host` must be `127.0.0.1:port` or `localhost:port` |
| browser extension | `POST /hello /add /batch /probe /show` | `Origin` must be `chrome-extension://…` (pages can't fake it), approved once by the user; JSON bodies only |
| app window | `/api/*` | `X-ADM-Token` header with the random token generated at start-up and passed in the window's URL |
| second ADM.exe | `POST /show` without `Origin` | can only bring the window forward |

## Download engine (HTTP)

1. Probe with `Range: bytes=0-`. A 206 reply means ranges work, so the download is resumable and can be split.
2. Start with one segment. Each second, while there are free connection slots, split the active segment with
   the most bytes left at its midpoint and give the second half to a new connection.
3. Every connection writes with `WriteAt` into a pre-sized `.admpart` file. Positions are saved, so pause,
   crash or restart resume exactly.
4. When done: verify the size, then rename. Names are reserved so two downloads never write the same file.

## Video streams

`streams.go` parses HLS master and media playlists and DASH MPDs (SegmentTemplate with `$Number$`/`$Time$` and
SegmentTimeline, SegmentList, SegmentBase, multi-period). It picks the quality, downloads segments in parallel
(resumable per segment), decrypts AES-128 HLS with Go's `crypto/aes`, and joins the tracks. ffmpeg, if present,
remuxes to `.mp4` (`-c copy`, no re-encoding). DRM signals (SAMPLE-AES, KEYFORMAT, `ContentProtection` with
Widevine, PlayReady or FairPlay) stop the download with an explanation.

## Peer-to-peer

See [P2P.md](P2P.md).

## Data on disk (`%APPDATA%\ADM`)

| file | content |
| --- | --- |
| `settings.json` | options |
| `downloads.json` | the download list, with saved segments for resume and per-download headers |
| `torrents/*.torrent` | metadata of torrents being downloaded or shared |
| `adm.log` | log of the current run |
