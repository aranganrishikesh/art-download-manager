> **About this file.** Design research written before ADM was built. It surveys the features and workflow of
> existing download managers from public sources only (feature pages, store listings, public reviews). No other
> product's code, assets or text were used. ADM is an independent project.

# Recon map: Internet Download Manager (Windows desktop + browser extension)

Scope: the core loop: the browser catches a download, the desktop app accelerates it with
multi-connection segmentation, it can pause and resume, and it is filed by category. On top of that
come the video "download panel" over web players, the context menu, Download All, the queue
and scheduler, the speed limiter and clipboard monitoring.
For: Art Download Manager (ADM), an independent project with its own name and branding (no IDM marks or assets).
Date: 2026-12-05

Clean-room note: built only from the public feature pages, store listings and reviews listed below.
No IDM binaries, scripts, assets or network endpoints were read or copied.

## Sources

| # | source | URL | notes |
| --- | --- | --- | --- |
| 1 | official features page | https://www.internetdownloadmanager.com/features.html | full feature list: acceleration, dynamic segmentation, resume, scheduler, grabber, categories, Download All, limits, AV check, proxy, auth, drag & drop, dark theme |
| 2 | extension permissions FAQ | https://internetdownloadmanager.com/register/new_faq/chrome_perms.html | what the extension does: sniff traffic for media, parse pages, show panel over players, hand captures to the native app |
| 3 | Edge Add-ons listing | https://microsoftedge.microsoft.com/addons/detail/idm-integration-module/llbjbkhnmlidjebalopleeepgdfgcpec | "Download with IDM" context menu + Download Panel over multimedia |
| 4 | Firefox AMO listing + reviews | https://addons.mozilla.org/firefox/addon/tonec-idm-integration-module | 4.6 stars; recurring complaints: panel disappears after updates, low-quality-only offers |
| 5 | Wikipedia | https://en.wikipedia.org/wiki/Internet_Download_Manager | Windows-only, Tonec Inc. |
| 6 | pricing (third-party) | https://www.softwaresuggest.com/internet-download-manager/pricing | 1-year and lifetime licences, about $25 / $50 list |
| 7 | ghacks tutorial | https://www.ghacks.net/2021/03/30/how-to-download-youtube-videos-with-internet-download-manager/ | panel flow on video sites |

## Core loop

Click any download (or play any video) in the browser → the extension hands it to the desktop app, which
downloads it faster over several connections and can resume it after any interruption.

## Screens

| ID | screen | route / how to reach | purpose | key components | states seen |
| --- | --- | --- | --- | --- | --- |
| S01 | Main window | app launch | list every download | toolbar, category tree, download table, status bar | empty, filled, downloading, error |
| S02 | Add URL | toolbar "Add URL" / Ctrl+N / clipboard catch | add a link by hand | URL field, referrer, auth fields | empty, invalid URL |
| S03 | Download File Info | after any capture | confirm name, category, folder | filename, category picker, save-as, description, Start / Later / Cancel | probing, ready, error |
| S04 | Download progress | starting a download, or double-clicking a row | live progress | status, size, rate, time left, resume capability, progress bar, segment map, connections table, speed limiter | connecting, downloading, paused, error |
| S05 | Download complete | when a download finishes | next action | Open, Open folder, Close, "don't show again" | – |
| S06 | Options | toolbar "Options" | settings | tabs: General, Connection, Save To, File types, Video, Browser | – |
| S07 | Scheduler | toolbar "Scheduler" | timed queue start/stop | start time, stop time, max concurrent, on-finish action | on, off |
| S08 | Download All (batch) | context menu "Download all links" | pick many links from a page | filter by type, checklist, select all/none | empty, filtered |
| S09 | Properties | right-click → Properties | details of one item | URL, referrer, save path, size, description | – |
| E01 | Download panel (in page) | hover / play a video | grab the video | "Download this video" button, quality menu, DRM notice | hidden, single, multi-quality, protected |
| E02 | Extension popup | toolbar icon | media found on this tab + on/off | media list, client status, toggles | client offline, no media, list |
| E03 | Extension options | popup → Settings | integration settings | capture toggle, file types (synced from app), min size, port | – |
| E04 | Context menu | right-click link / video / page | send to app | "Download with ADM", "Download all links with ADM" | – |

## Flows

```
F01 Browser download is taken over
    click link -> E (intercept) -> S03 -> S04 -> S05
    happy path clicks: 2 (link, Start Download)
    edge: client not running (browser keeps the download), POST-only/blob link (browser keeps), duplicate name

F02 Download a video from a page
    E01 hover -> pick quality -> S03 -> S04 -> S05
    happy path clicks: 3
    edge: HLS master with many variants, DASH with separate audio, AES-128 HLS, live stream, DRM (refuse), no ffmpeg (keep .ts / separate tracks)

F03 Add URL by hand
    S01 -> S02 -> S03 -> S04
    edge: server without Range support (single connection, not resumable), redirects, auth

F04 Pause and resume
    S04 Pause -> S01 Resume -> S04
    edge: app restarted between (state persisted), link expired (403: error, re-capture from browser)

F05 Download all links on a page
    E04 -> S08 -> filter -> Download
F06 Scheduled queue
    S07 set time -> queue runs -> optional shut down
F07 Clipboard catch
    copy URL -> S02 prefilled
```

## Components

| component | variants | states | used on |
| --- | --- | --- | --- |
| Toolbar button | icon+label | default, disabled | S01 |
| Category tree | All, Compressed, Documents, Music, Programs, Video, Unfinished, Finished | selected | S01 |
| Download table | sortable columns | empty, selection, multi-select | S01 |
| Progress bar | determinate, indeterminate | – | S04, S01 |
| Segment map | canvas strip, one band per connection | – | S04 |
| Modal dialog | form, confirm | – | S02, S03, S05–S09 |
| In-page panel | button, menu | idle, hover, loading, protected | E01 |

## Inferred data model

```
Download  id, url, final_url, filename, save_dir, kind (http|hls|dash), size, downloaded,
          status (queued|downloading|paused|complete|error), category, description,
          referrer, headers (cookies, UA), resumable, segments [(pos,end)], variant, created, finished
          evidence: S03 fields, S04 connection table, S01 columns. confidence: high
Category  name, extensions[], folder      evidence: S06 Save To tab. confidence: high
Settings  connections, max_concurrent, speed_limit, capture_exts, clipboard, ffmpeg_path, port, schedule
          evidence: S06/S07. confidence: high
```

Relationships: Category 1-n Download (by extension); Settings global.

## Feature matrix

See `features.csv`. Must: 16, should: 13, could: 6, skip: 5.

## Out of scope (cannot or should not be cloned)

- DRM-protected streams (Widevine / PlayReady / FairPlay, e.g. Netflix, Prime, Disney+, Spotify): getting around DRM is illegal under DMCA §1201 / EU InfoSoc Art. 6. ADM detects it and says so.
- Site-specific scrapers for platforms whose terms forbid downloading (for example YouTube's signature-ciphered streams). ADM catches what the page actually plays and adds no per-site circumvention.
- IDM's name, logo, icons, toolbar skins and installer.
- Licence/registration system (yours to decide in /replica-launch).
- Antivirus integration, FTP/MMS protocols, Windows system tray (Tk has none).

## Size

Screens 9 + 4 extension surfaces, flows 7, entities 3. Hard parts: dynamic segmentation with live
re-splitting; HLS/DASH parsing, AES-128, muxing; a safe localhost bridge (no CSRF from web pages).
Size: M.
