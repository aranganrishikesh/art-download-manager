# Contributing to Art Download Manager (ADM)

Thanks for helping. This page covers how to build, test and send changes.

## Ground rules

- **Standard library only.** ADM has no third-party Go modules, so it builds anywhere with just Go and every line
  can be reviewed. Please don't add dependencies. If you think one is unavoidable, open an issue first.
- **No DRM circumvention, and no per-site scrapers that defeat a site's technical protections.** Pull requests
  that add these will be closed. See [docs/LEGAL.md](docs/LEGAL.md).
- **No telemetry.** ADM talks only to the servers the user downloads from, BitTorrent peers, trackers and the DHT.
- Keep the security model intact: the local API listens on 127.0.0.1 only, extension calls need an approved
  extension origin, and app-window calls need the per-run token. See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).
- Treat everything from the network as hostile: torrents, playlists, manifests, headers and file names. Limit sizes,
  validate lengths, and never let a remote name pick a path outside the download folder.

## Setup

- Go 1.24+
- For stream tests: ffmpeg on `PATH`
- For the end-to-end test: Python 3, `pip install playwright`, `playwright install chromium`
- Optional, to rebuild Windows resources: `llvm-windres` (LLVM) or `windres` (MinGW)

## Build and run

```sh
go build -o adm ./cmd/adm && ./adm          # Linux/macOS dev build; the window opens in your browser
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H=windowsgui" -o ADM.exe ./cmd/adm
```

Useful environment variables for development:

| variable | effect |
| --- | --- |
| `ADM_HOME` | folder for settings, the download list and logs (instead of `%APPDATA%\ADM`) |
| `ADM_NO_WINDOW=1` | never open windows (tests, headless) |
| `ADM_AUTO_APPROVE=1` | approve browser extensions without asking (**tests only**) |
| `ADM_TOKEN` | fixed token for the app-window API (tests) |

## Tests

```sh
gofmt -l .                     # must print nothing
go vet ./... && GOOS=windows go vet ./...
go test -race ./...
go build -o /tmp/adm ./cmd/adm && python tests/e2e/test_e2e.py /tmp/adm
```

CI runs all of these on every pull request. New features need tests. Most can use the local test servers in
`cmd/adm/core_test.go` (HTTP with Range support, ffmpeg-made HLS/DASH) and `internal/bt/bt_test.go` (HTTP/UDP
trackers, DHT-only swarms).

## Windows resources

`cmd/adm/rsrc_windows_amd64.syso` holds the icon, version information and manifest. After editing anything in
`cmd/adm/winres/` (bump the version in `adm.rc` for releases):

```sh
cd cmd/adm/winres
llvm-windres --target=x86_64-w64-mingw32 -O coff adm.rc -o ../rsrc_windows_amd64.syso
```

## The browser extension

`extension/` is plain Manifest V3 JavaScript with no build step. Load it unpacked to try changes. ADM embeds the
same folder into the exe (the **Save extension folder** button), so there is only one copy. Bump `version` in
`manifest.json` when you change it.

## Pull requests

1. Fork, branch from `main`, keep each PR to one topic.
2. Run the checks above.
3. Describe what changed and how you tested it. Add screenshots for UI changes.
4. Add a line to `CHANGELOG.md` under *Unreleased*.

By contributing you agree your work is released under the [MIT License](LICENSE).

## Releasing (maintainers)

1. Update `AppVersion` in `cmd/adm/config.go`, `Version` in `internal/bt/client.go`, `winres/adm.rc`, and
   `extension/manifest.json`. Regenerate the `.syso`.
2. Move *Unreleased* in `CHANGELOG.md` under the new version.
3. Tag `vX.Y.Z` and push the tag. The release workflow builds `ADM.exe` and the extension zip, and publishes
   them with SHA-256 checksums.
