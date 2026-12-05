# Privacy policy

*Applies to the Art Download Manager (ADM) desktop app and its browser extension.*

**Art Download Manager collects no personal data and has no analytics or telemetry.** Nothing is sent to the ADM developers.

## What stays on your computer

- The extension sends the downloads and media you choose (address, page address, page title, and the cookies and
  request headers needed to download that file) **only to the ADM app on the same computer**, at
  `http://127.0.0.1:6801`.
- ADM stores your settings, the download list (including those cookies, so interrupted downloads can resume) and
  `.torrent` files in `%APPDATA%\ADM` on your computer. Removing a download from the list deletes its saved data.
  Uninstalling is just deleting ADM.exe and that folder.

## What goes over the network

- Requests to the websites you download from, exactly as your browser would make them.
- When you use peer-to-peer: BitTorrent trackers, the DHT and other peers see your IP address and which torrents
  you download or share. That is how BitTorrent works. You can turn P2P off in Options → P2P.

## Extension permissions

| permission | why |
| --- | --- |
| downloads | to hand browser downloads to ADM |
| webRequest, host access to all sites | to notice video/audio streams on pages you visit, and to pass the headers a site requires |
| cookies | to send a download's own site cookies to ADM, so downloads behind your login work |
| tabs, contextMenus, notifications, storage | the toolbar popup, right-click menu, error messages and your settings |

Questions: open an issue on the project's GitHub page.
