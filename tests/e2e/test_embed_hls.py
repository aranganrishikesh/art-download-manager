"""End-to-end test for video hosts that play HLS inside an embed iframe (LuluStream-style).

Three local servers on different origins:
  site   the page the user visits; it embeds the player in an iframe and then changes its
         address with history.pushState (as players and ad scripts do)
  embed  the player page, on its own domain
  cdn    serves the playlists and segments only when the Referer comes from the embed
         domain (hotlink protection), with tokenised URLs; one playlist is disguised as
         master.txt sent as text/plain

It checks that the extension lists the stream, that ADM can check it with the page's own
headers, and that ADM downloads it.

    python tests/e2e/test_embed_hls.py /path/to/adm
"""

import asyncio
import http.server
import json
import os
import shutil
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request

from playwright.async_api import async_playwright

BIN = os.path.abspath(sys.argv[1])
ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
TMP = tempfile.mkdtemp(prefix="adm_embed_")
CDN_DIR = os.path.join(TMP, "cdn")
TOKEN = "embedtoken"
FF = shutil.which("ffmpeg") or "ffmpeg"
PORT = 6831


class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *a):
        pass


def serve(handler):
    class S(socketserver.ThreadingMixIn, http.server.HTTPServer):
        daemon_threads = True
    s = S(("127.0.0.1", 0), handler)
    threading.Thread(target=s.serve_forever, daemon=True).start()
    return "http://127.0.0.1:%d" % s.server_address[1]


ORIGINS = {}


class Cdn(Quiet):
    def __init__(self, *a, **kw):
        super().__init__(*a, directory=CDN_DIR, **kw)

    def do_GET(self):
        ref = self.headers.get("Referer", "")
        if not ref.startswith(ORIGINS["embed"]):          # hotlink protection
            self.send_response(403)
            self.send_header("Content-Type", "text/html")
            self.end_headers()
            self.wfile.write(b"<h1>403 Forbidden</h1>")
            return
        path, _, query = self.path.partition("?")
        if path.endswith(".m3u8") and "t=ok" not in query:  # tokenised playlist URLs
            self.send_error(410)
            return
        if path == "/hls2/master.txt":                      # disguised playlist
            body = open(os.path.join(CDN_DIR, "hls", "master.m3u8"), "rb").read()
            self.send_response(200)
            self.send_header("Content-Type", "text/plain")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.path = path
        super().do_GET()

    def end_headers(self):
        self.send_header("Access-Control-Allow-Origin", "*")
        super().end_headers()

    def guess_type(self, path):
        return "application/vnd.apple.mpegurl" if path.endswith(".m3u8") else super().guess_type(path)


class Embed(Quiet):
    def do_GET(self):
        cdn = ORIGINS["cdn"]
        if self.path.startswith("/e/plain"):
            src = cdn + "/hls/master.m3u8?t=ok&e=99"
        else:
            src = cdn + "/hls2/master.txt"
        body = ("""<!doctype html><title>player</title><video width=640 height=360 muted></video>
<script>
// a player fetches its playlist (the Referer is this embed page's origin)
fetch(%s).then(r => r.text()).then(t => {
  const v = t.split("\\n").find(l => l && !l.startsWith("#"));
  if (v) fetch(new URL(v, %s).href);
});
</script>""" % (json.dumps(src), json.dumps(cdn + "/hls/"))).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


class Site(Quiet):
    def do_GET(self):
        which = "plain" if "plain" in self.path else "txt"
        body = ("""<!doctype html><title>Holiday film</title>
<iframe src="%s/e/%s" width=660 height=380></iframe>
<script>setTimeout(() => history.pushState({}, "", location.pathname + "?watching=1"), 1500)</script>"""
                % (ORIGINS["embed"], which)).encode()
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def build_cdn():
    os.makedirs(os.path.join(CDN_DIR, "hls"))
    movie = os.path.join(TMP, "movie.mp4")
    subprocess.run([FF, "-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=25", "-f", "lavfi",
                    "-i", "sine=frequency=440", "-t", "6", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac",
                    "-shortest", movie], check=True)
    # segments are named like images, as some hosts do; the playlists' own URLs carry the token
    subprocess.run([FF, "-loglevel", "error", "-i", movie, "-c", "copy", "-hls_time", "2", "-hls_playlist_type", "vod",
                    "-hls_segment_filename", os.path.join(CDN_DIR, "hls", "seg%03d.jpg"),
                    os.path.join(CDN_DIR, "hls", "index-v1.m3u8")], check=True)
    with open(os.path.join(CDN_DIR, "hls", "master.m3u8"), "w") as f:
        f.write("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900000,RESOLUTION=640x360\nindex-v1.m3u8?t=ok\n")


def api(path, body=None):
    req = urllib.request.Request("http://127.0.0.1:%d/api/%s" % (PORT, path),
                                 data=json.dumps(body).encode() if body is not None else None,
                                 headers={"X-ADM-Token": TOKEN, "Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.load(r)


def start_adm():
    home = os.path.join(TMP, "home")
    os.makedirs(home)
    with open(os.path.join(home, "settings.json"), "w") as f:
        json.dump({"download_dir": os.path.join(TMP, "downloads"), "show_start_dialog": False, "bridge_port": PORT}, f)
    env = dict(os.environ, ADM_HOME=home, ADM_NO_WINDOW="1", ADM_AUTO_APPROVE="1", ADM_TOKEN=TOKEN, HOME=TMP)
    p = subprocess.Popen([BIN], env=env)
    for _ in range(50):
        try:
            urllib.request.urlopen("http://127.0.0.1:%d/ping" % PORT, timeout=1)
            return p
        except Exception:
            time.sleep(0.1)
    raise RuntimeError("ADM did not start")


async def main():
    build_cdn()
    ORIGINS["cdn"] = serve(Cdn)
    ORIGINS["embed"] = serve(Embed).replace("127.0.0.1", "localhost")   # a different origin from the site
    site = serve(Site)
    adm = start_adm()
    R = {}
    try:
        async with async_playwright() as p:
            ext = os.path.join(ROOT, "extension")
            ctx = await p.chromium.launch_persistent_context(
                os.path.join(TMP, "profile"), headless=True, channel="chromium",
                args=["--disable-extensions-except=" + ext, "--load-extension=" + ext])
            sw = ctx.service_workers[0] if ctx.service_workers else await ctx.wait_for_event("serviceworker")
            await sw.evaluate("async () => { const s = (await chrome.storage.local.get('settings')).settings || {};"
                              " s.port = %d; await chrome.storage.local.set({settings: s}); }" % PORT)
            for _ in range(40):
                await sw.evaluate("() => checkClient(true, true)")
                if await sw.evaluate("() => client.approved"):
                    break
                await asyncio.sleep(0.25)
            R["extension connected"] = await sw.evaluate("() => client.approved")

            for which in ("plain", "txt"):
                page = await ctx.new_page()
                await page.goto(site + "/watch-" + which)
                await asyncio.sleep(3)   # player loads, then the page changes its address in place
                tab = await sw.evaluate("async (u) => (await chrome.tabs.query({})).find(t => t.url.startsWith(u)).id",
                                        site + "/watch-" + which)
                labels = await sw.evaluate("async (t) => (await entriesForTab(t, '', false)).map(e => e.label)", tab)
                R["listed (%s)" % which] = labels
                if os.environ.get("DEBUG"): R["raw (%s)" % which] = await sw.evaluate("async (t) => (await getTabMedia(t)).map(m => [m.url, m.kind, m.ct, m.unverified, m.master, m.guessed])", tab)
                if which == "plain":
                    await sw.evaluate("""async (t) => { const es = await entriesForTab(t, '', false);
                        const e = es.find(e => e.media && e.variant !== undefined);
                        if (e) await downloadEntry(e, await chrome.tabs.get(t)); }""", tab)
                await page.close()
            await ctx.close()

        end = time.time() + 60
        items = []
        while time.time() < end:
            items = api("state")["items"]
            if items and all(i["status"] in ("complete", "error") for i in items):
                break
            time.sleep(0.5)
        R["download"] = [(i["kind"], i["filename"], i["status"], i["error"], i["size"]) for i in items]
    finally:
        adm.terminate()
        adm.wait(10)
    for k, v in R.items():
        print("%-28s %s" % (k, v))
    ok = (R.get("extension connected")
          and any("360p" in l for l in R.get("listed (plain)", []))
          and len([l for l in R.get("listed (plain)", []) if "HLS" in l]) == 1     # variant playlist not listed twice
          and any("360p" in l for l in R.get("listed (txt)", []))
          and any(d[2] == "complete" and d[4] > 50_000 for d in R.get("download", [])))
    print("ALL OK" if ok else "FAILED")
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
