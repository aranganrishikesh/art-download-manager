"""End-to-end test: two real ADM processes + the real browser extension in Chromium.

  * the extension connects to ADM, finds the videos on a page and hands them over (MP4 + HLS)
  * a .zip download in the browser is taken over by ADM
  * ADM "B" shares a file over peer-to-peer; clicking its magnet link in the browser makes ADM "A"
    download it from B (via a local test tracker)
  * the app window works (screenshots go to docs/screenshots)

Run from the repo root:
    go build -o /tmp/adm ./cmd/adm && python tests/e2e/test_e2e.py /tmp/adm
Needs: pip install playwright && playwright install chromium; ffmpeg on PATH.
"""
import asyncio
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, SimpleHTTPRequestHandler, ThreadingHTTPServer

from playwright.async_api import async_playwright

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
BIN = sys.argv[1] if len(sys.argv) > 1 else "/tmp/adm"
TMP = tempfile.mkdtemp(prefix="adm_e2e_")
WWW = os.path.join(TMP, "www")
SHOTS = os.path.join(ROOT, "docs", "screenshots")
os.makedirs(WWW)
os.makedirs(SHOTS, exist_ok=True)
FF = shutil.which("ffmpeg")
TOKEN = "e2e-token"
A, B = "http://127.0.0.1:6801", "http://127.0.0.1:6802"

# ---------------------------------------------------------------- local test tracker
PEERS = {}


class Tracker(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_GET(self):
        q = urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query, encoding="latin-1")
        ih = q["info_hash"][0]
        me = ("127.0.0.1", int(q["port"][0]))
        peers = PEERS.setdefault(ih, set())
        compact = b"".join(bytes([127, 0, 0, 1]) + p[1].to_bytes(2, "big") for p in peers if p != me)
        peers.add(me)
        body = b"d8:intervali30e5:peers%d:" % len(compact) + compact + b"e"
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


class Site(SimpleHTTPRequestHandler):
    def __init__(self, *a, **kw):
        super().__init__(*a, directory=WWW, **kw)

    def log_message(self, *a):
        pass

    def end_headers(self):
        if self.path.endswith(".zip"):
            self.send_header("Content-Disposition", 'attachment; filename="tool.zip"')
        super().end_headers()

    def guess_type(self, path):
        return "application/vnd.apple.mpegurl" if path.endswith(".m3u8") else super().guess_type(path)

    def handle(self):
        try:
            super().handle()
        except (BrokenPipeError, ConnectionResetError):
            pass


def serve(handler):
    srv = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    srv.daemon_threads = True
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return "http://127.0.0.1:%d" % srv.server_address[1]


def api(base, path, body=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + "/api/" + path, data=data, method="POST" if data else "GET",
                                 headers={"X-ADM-Token": TOKEN, "Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)


def start_adm(name, port, tracker):
    home = os.path.join(TMP, name)
    os.makedirs(home)
    with open(os.path.join(home, "settings.json"), "w") as f:
        json.dump({"download_dir": os.path.join(TMP, name + "-downloads"), "show_start_dialog": False, "bridge_port": port,
                   "p2p_port": 7000 + port % 100 * 10, "p2p_dht": False, "share_trackers": [tracker]}, f)
    env = dict(os.environ, ADM_HOME=home, ADM_NO_WINDOW="1", ADM_AUTO_APPROVE="1", ADM_TOKEN=TOKEN, HOME=TMP)
    p = subprocess.Popen([BIN], env=env)
    for _ in range(50):
        try:
            urllib.request.urlopen("http://127.0.0.1:%d/ping" % port, timeout=1)
            return p
        except Exception:
            time.sleep(0.1)
    raise RuntimeError("ADM did not start")


def build_site():
    subprocess.run([FF, "-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-f", "lavfi",
                    "-i", "sine=frequency=500", "-t", "6", "-c:v", "libx264", "-b:v", "2M", "-pix_fmt", "yuv420p", "-c:a", "aac",
                    "-shortest", "-movflags", "+faststart", os.path.join(WWW, "movie.mp4")], check=True)
    os.makedirs(os.path.join(WWW, "hls"))
    subprocess.run([FF, "-loglevel", "error", "-i", os.path.join(WWW, "movie.mp4"), "-c", "copy", "-hls_time", "2",
                    "-hls_playlist_type", "vod", os.path.join(WWW, "hls", "v360.m3u8")], check=True)
    with open(os.path.join(WWW, "hls", "master.m3u8"), "w") as f:
        f.write("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=640x360\nv360.m3u8\n")
    with open(os.path.join(WWW, "tool.zip"), "wb") as f:
        f.write(os.urandom(900_000))


async def main():
    build_site()
    tracker = serve(Tracker) + "/announce"
    site = serve(Site)
    pa = start_adm("A", 6801, tracker)
    pb = start_adm("B", 6802, tracker)
    R, errors = {}, []
    try:
        # B shares a file
        shared = os.path.join(TMP, "lecture-recording.mp4")
        with open(shared, "wb") as f:
            f.write(os.urandom(4_000_000))
        sid = api(B, "share", {"path": shared})["id"]
        magnet = ""
        for _ in range(100):
            it = [i for i in api(B, "state")["items"] if i["id"] == sid][0]
            if it.get("magnet") and it["status"] == "seeding":
                magnet = it["magnet"]
                break
            time.sleep(0.2)
        R["B shares, magnet ready"] = bool(magnet)
        with open(os.path.join(WWW, "index.html"), "w") as f:
            f.write("""<!doctype html><title>Test Video Page</title>
<video id=v src="movie.mp4" width=640 height=360 muted controls></video>
<p><a id=zip href="tool.zip">Download tool</a> <a id=mag href="%s">Lecture (magnet)</a></p>
<script>fetch('hls/master.m3u8').then(r => r.text()).then(() => fetch('hls/v360.m3u8'));</script>""" % magnet)

        async with async_playwright() as p:
            ext = os.path.join(ROOT, "extension")
            ctx = await p.chromium.launch_persistent_context(
                os.path.join(TMP, "profile"), headless=True, channel="chromium", viewport={"width": 1180, "height": 720},
                args=["--disable-extensions-except=" + ext, "--load-extension=" + ext], accept_downloads=True)
            sw = ctx.service_workers[0] if ctx.service_workers else await ctx.wait_for_event("serviceworker")
            for _ in range(40):
                if await sw.evaluate("() => client.approved"):
                    break
                await asyncio.sleep(0.25)
            R["extension connected"] = await sw.evaluate("() => client.approved")
            page = await ctx.new_page()
            await page.goto(site + "/index.html")
            await page.evaluate("document.getElementById('v').play()")
            await asyncio.sleep(3)
            tab_id = await sw.evaluate("async () => (await chrome.tabs.query({url: '%s/*'}))[0].id" % site)
            R["video qualities listed"] = await sw.evaluate("async (t) => (await entriesForTab(t, '', false)).map(e => e.label)", tab_id)
            box = await page.locator("#v").bounding_box()
            await page.mouse.move(box["x"] + 100, box["y"] + 100)
            await asyncio.sleep(0.5)
            R["panel over video"] = await page.evaluate("getComputedStyle(document.querySelector('adm-panel')).display") == "block"
            await sw.evaluate("""async (t) => { const es = await entriesForTab(t, '', false); const tab = await chrome.tabs.get(t);
                await downloadEntry(es.find(x => x.media && x.media.kind === 'hls'), tab);
                await downloadEntry(es.find(x => x.media && x.media.kind === 'http'), tab); }""", tab_id)
            await page.click("#zip")
            await asyncio.sleep(1)
            await page.click("#mag")  # magnet link -> ADM A (peer-to-peer)
            await asyncio.sleep(1)

            ui = await ctx.new_page()
            ui.on("console", lambda m: errors.append(m.text) if m.type == "error" else None)
            ui.on("pageerror", lambda e: errors.append(str(e)))
            await ui.goto(A + "/ui/?t=" + TOKEN)
            end = time.time() + 90
            while time.time() < end:
                st = api(A, "state")["items"]
                if len(st) >= 4 and all(i["status"] in ("complete", "error", "seeding") for i in st):
                    break
                await asyncio.sleep(0.5)
            await ui.click("#tbody tr:has-text('lecture-recording')")
            await asyncio.sleep(1.2)
            await ui.screenshot(path=os.path.join(SHOTS, "main-window.png"))
            await ui.click("[data-act=share]")
            await asyncio.sleep(0.4)
            await ui.screenshot(path=os.path.join(SHOTS, "share-dialog.png"))
            await ui.click(".modal footer .btn:not(.primary)")
            await ui.click("[data-act=options]")
            await ui.click(".tabs button[data-t=P2P]")
            await asyncio.sleep(0.3)
            await ui.screenshot(path=os.path.join(SHOTS, "options-p2p.png"))
            await ui.click(".modal footer .btn:not(.primary)")
            # B's window: the share with its magnet link
            uib = await ctx.new_page()
            await uib.goto(B + "/ui/?t=" + TOKEN)
            await asyncio.sleep(1)
            await uib.click("#tbody tr:first-child")
            await asyncio.sleep(1)
            await uib.screenshot(path=os.path.join(SHOTS, "sharing.png"))
            await ctx.close()

        items = api(A, "state")["items"]
        R["downloads in A"] = [(i["kind"], i["filename"], i["status"], i["error"]) for i in items]
        z = [i for i in items if i["filename"] == "tool.zip"]
        R["zip taken over, intact"] = bool(z) and z[0]["status"] == "complete" and \
            hashlib.md5(open(z[0]["path"], "rb").read()).hexdigest() == hashlib.md5(open(os.path.join(WWW, "tool.zip"), "rb").read()).hexdigest()
        t = [i for i in items if i["kind"] == "torrent"]
        R["magnet click -> P2P download, intact"] = bool(t) and t[0]["status"] in ("complete", "seeding") and \
            hashlib.md5(open(t[0]["path"], "rb").read()).hexdigest() == hashlib.md5(open(shared, "rb").read()).hexdigest()
        R["js errors"] = errors
    finally:
        for proc in (pa, pb):
            proc.terminate()
            proc.wait(10)
    for k, v in R.items():
        print("%-40s %s" % (k, v))
    ok = all([R.get("B shares, magnet ready"), R.get("extension connected"), R.get("panel over video"),
              R.get("zip taken over, intact"), R.get("magnet click -> P2P download, intact"), not errors,
              any("360p" in e for e in R.get("video qualities listed", []))])
    print("ALL OK" if ok else "FAILED")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
