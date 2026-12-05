# Peer-to-peer in Art Download Manager (ADM)

ADM speaks the standard **BitTorrent** protocol, so it works with every other BitTorrent app. The implementation
is in `internal/bt` and uses only Go's standard library.

## What users can do

- **Download** a magnet link or `.torrent` file: click it in the browser (with the extension), paste it into
  *Add URL*, or use *Add URL → Open a .torrent file*.
- **Share** a file or folder: toolbar → *Share (P2P)*, or right-click a finished download → *Share with others*.
  ADM hashes the file, starts seeding it from where it is, and shows a magnet link to send. Stopping or removing a
  share never deletes the original.
- **Seeding:** finished torrents keep uploading until the ratio set in Options → P2P (default 1.0), or until the
  user stops them. Shares seed until stopped.

## Supported specifications

| BEP | what | status |
| --- | --- | --- |
| [3](https://www.bittorrent.org/beps/bep_0003.html) | protocol, .torrent files, HTTP trackers | yes |
| [5](https://www.bittorrent.org/beps/bep_0005.html) | DHT (trackerless) | yes: ping, find_node, get_peers, announce_peer |
| [9](https://www.bittorrent.org/beps/bep_0009.html) | metadata from peers (magnets) | yes, download and serve |
| [10](https://www.bittorrent.org/beps/bep_0010.html) | extension protocol | yes |
| [12](https://www.bittorrent.org/beps/bep_0012.html) | multiple trackers | yes (flattened) |
| [15](https://www.bittorrent.org/beps/bep_0015.html) | UDP trackers | yes |
| [23](https://www.bittorrent.org/beps/bep_0023.html) | compact peer lists | yes (IPv4 and IPv6 from trackers) |
| 6, 11, 14, 29, 52 | fast extension, PEX, local discovery, uTP, v2 | not yet: good first contributions |

## How it works

- **Piece picking:** finish started pieces first, then rarest-first among the pieces a peer has (random
  tie-break), then end-game mode (duplicate the last requests and cancel the extras when they arrive).
- **Verification:** every piece is SHA-1 checked before it is written. Bad pieces are thrown away and fetched again.
  When a torrent is added, data already on disk is checked, which is how resume works.
- **Choking:** every 10 s, unchoke the 4 interested peers that gave us the most (or, when seeding, took the most),
  plus one optimistic slot rotated every 30 s.
- **Limits:** up to 50 peers per torrent (adjustable), 250 queued requests per peer, messages up to 2 MiB,
  metadata up to 16 MiB, and a DHT answer budget of 200 queries per second.
- **File safety:** every path element from a torrent is cleaned (`..`, separators, drive letters, reserved
  names like `CON`), and the final path must stay inside the download folder.
- **Ports:** one TCP port for peers and the same UDP port for the DHT (default 6881, next free port if busy).
  The client starts only when a torrent is first used, so ADM opens no port otherwise. There is no UPnP yet,
  so for incoming connections from the internet, forward the port on your router.

## Privacy

Peers, trackers and DHT nodes see your IP address and the torrents you download or share. This is true of every
BitTorrent client. ADM tells users this in the share dialog and in [PRIVACY.md](../PRIVACY.md).

## Testing

`internal/bt/bt_test.go` runs real swarms on localhost: seeder plus leechers via `.torrent`, via magnet (metadata
from peers), via a UDP tracker, and trackerless via the DHT. It also covers resume checking and path safety.
`cmd/adm/core_test.go` tests sharing and downloading through the app's API, and `tests/e2e` clicks a magnet link
in a real browser and downloads it from a second ADM process.
