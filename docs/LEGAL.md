# Legal notes and acceptable use

*This is practical guidance for users and maintainers, not legal advice. Laws differ by country. If you plan to
distribute ADM commercially, talk to a lawyer.*

## The short version

- **Writing and publishing a download manager, a video grabber or a BitTorrent client is legal** in most
  countries. Browsers, `curl`, yt-dlp, qBittorrent and Transmission are all legal software.
- **What users download or share is their responsibility.** Copying or sharing copyrighted work without
  permission is infringement, whatever tool is used.
- **Breaking DRM is the line ADM does not cross.** Getting around technical protection measures is illegal in many
  places (for example US DMCA §1201 and EU Directive 2001/29/EC Art. 6), even for content you could watch. ADM
  detects Widevine, PlayReady, FairPlay and SAMPLE-AES streams and refuses them.

## What ADM does and doesn't do

| ADM does | ADM doesn't |
| --- | --- |
| download what your browser is already allowed to fetch, with your own cookies | log in as anyone else or bypass paywalls |
| save plain HLS/DASH streams, including standard AES-128 HLS whose key the site gives its own player | decrypt DRM (Widevine, PlayReady, FairPlay, SAMPLE-AES) |
| share files you choose over BitTorrent | include torrent search or link to piracy sites |
| show the DRM status so users know why a video can't be saved | add per-site code to defeat a site's anti-download measures |

Please keep it this way in contributions (see [CONTRIBUTING.md](../CONTRIBUTING.md)).

## Peer-to-peer

BitTorrent is used legitimately for Linux distributions, game patches, open datasets and Creative Commons films.
The same rules apply as for any other download: share only what you own or may redistribute. Things users should
know (the app and README say so):

- your IP address is visible to the peers you exchange data with;
- while a torrent is *seeding*, you are distributing it;
- you can turn P2P off entirely in Options → P2P, and set a ratio at which seeding stops.

## Publishing

- **Name and trademarks.** The project is published as **Art Download Manager**. Use that full name in store
  listings, not just "ADM", because other download apps already use that short name. Don't use other products'
  names or logos in the app name, icon or listing; saying it is "an alternative to X" is generally fine. Before
  publishing, search the stores and trademark registers for "Art Download Manager" as well.
- **Chrome Web Store.** Google's policies forbid extensions that make unauthorized downloads of streaming content,
  and the store has a long-standing practice of rejecting extensions that download from YouTube. ADM's extension has
  no YouTube-specific code; keep it that way if you list it there, and describe it accurately (a download manager
  and media grabber for sites that allow downloading).
- **Microsoft Edge Add-ons and Firefox Add-ons** have similar rules about copyright and deceptive behaviour.
  Read them before submitting.
- **Privacy.** Stores require a privacy policy. ADM collects nothing; [PRIVACY.md](../PRIVACY.md) says so and can be
  linked from listings.
- **Code signing.** Unsigned Windows executables get SmartScreen warnings and are more likely to be flagged by
  antivirus. A code-signing certificate (or the free SignPath Foundation program for open-source projects) fixes
  most of this.

## License

ADM's code is MIT-licensed (see [LICENSE](../LICENSE)). The MIT license gives no warranty and puts no restriction on
use, so this page is a request about how to use ADM, not a license condition.
