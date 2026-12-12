/* Art Download Manager (ADM) extension: service worker.
 *  - takes over browser downloads and hands them to the ADM app
 *  - context menu "Download with ADM"
 *  - sniffs media requests (mp4/webm/mp3, HLS .m3u8, DASH .mpd) per tab for the video panel and popup
 *  - sends magnet: links and .torrent files to ADM's peer-to-peer downloader
 *  - talks to the app on http://127.0.0.1:<port>
 */
importScripts("common.js");

let settings = Object.assign({}, ADM_DEFAULTS);
// Connection state. It is kept in storage too: the browser stops this service worker
// when idle, and without it every wake-up would start with three round trips to ADM.
const client = { online: false, approved: false, checked: 0, version: "" };
const reqHeaders = new Map();     // requestId -> {headers}
const bypass = new Set();         // URLs we gave back to the browser
const probeCache = new Map();     // url -> {t, res}

const MEDIA_EXT = /\.(mp4|m4v|webm|mkv|mov|flv|f4v|avi|wmv|3gp|ogv|mp3|m4a|aac|ogg|oga|opus|wav|flac)$/i;
const SEGMENT_EXT = /\.(ts|m4s|m4f|cmfv|cmfa|vtt|webvtt|key|jpg|png)$/i;
const KEEP_HEADERS = ["referer", "origin", "authorization", "cookie", "user-agent"];

// ---------------------------------------------------------------------------
// settings
// ---------------------------------------------------------------------------
async function loadSettings() { settings = await admGetSettings(); }
async function loadClient() {
  try {
    const c = (await chrome.storage.session.get("client")).client;
    if (c && !client.checked) Object.assign(client, c);
  } catch (e) { /* */ }
}
const ready = Promise.all([loadSettings(), loadClient()]);

let savedClient = "";
function saveClient() {
  const k = JSON.stringify([client.online, client.approved, client.version]);
  chrome.storage.session.set({ client: { ...client } }).catch(() => {});
  if (k !== savedClient) { // content scripts read this to decide about magnet links
    savedClient = k;
    chrome.storage.local.set({ admClient: { online: client.online, approved: client.approved } }).catch(() => {});
  }
}
chrome.storage.onChanged.addListener((ch, area) => {
  if (area === "local" && ch.settings) settings = Object.assign({}, ADM_DEFAULTS, ch.settings.newValue || {});
});

// ---------------------------------------------------------------------------
// talking to the app
// ---------------------------------------------------------------------------
async function api(path, body, timeoutMs = 4000) {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    const opt = { signal: ctrl.signal, cache: "no-store" };
    if (body !== undefined) {
      opt.method = "POST";
      opt.headers = { "Content-Type": "application/json" };
      opt.body = JSON.stringify(body);
    }
    const r = await fetch(`http://127.0.0.1:${settings.port}${path}`, opt);
    const j = await r.json().catch(() => ({}));
    if (!r.ok) {
      const e = new Error(j.error || ("HTTP " + r.status));
      e.status = r.status;
      throw e;
    }
    return j;
  } finally {
    clearTimeout(timer);
  }
}

// interactive=true may show the "allow this extension?" prompt in the app.
async function checkClient(force = false, interactive = false) {
  await ready;
  const ttl = client.online && client.approved ? 20000 : 3000;
  if (!force && !interactive && Date.now() - client.checked < ttl) return client;
  try {
    const [ping, cfg] = await Promise.all([api("/ping", undefined, 1500), api("/config", undefined, 1500)]);
    client.online = ping.app === "ADM";
    client.version = ping.version || "";
    if (typeof cfg.approved === "boolean" && !interactive) client.approved = cfg.approved;
    if (Array.isArray(cfg.capture_exts) && cfg.capture_exts.length) {
      if (JSON.stringify(cfg.capture_exts) !== JSON.stringify(settings.captureExts) || cfg.capture_min_kb !== settings.minKB) {
        settings = await admSaveSettings({ captureExts: cfg.capture_exts, minKB: cfg.capture_min_kb || 0 });
      }
    }
    if (!client.approved || interactive) {
      const hello = await api("/hello", { name: chrome.runtime.getManifest().name }, interactive ? 185000 : 1500)
        .catch(() => ({ approved: false }));
      client.approved = !!hello.approved;
    }
  } catch (e) {
    client.online = false;
  }
  client.checked = Date.now();
  saveClient();
  return client;
}

// fresh: ADM answered recently and had approved us, so we can skip the check.
const fresh = () => client.online && client.approved && Date.now() - client.checked < 60000;

async function enrich(p, tab) {
  p.userAgent = navigator.userAgent;
  if (tab) {
    p.pageUrl = p.pageUrl || tab.url;
    p.title = p.title || tab.title;
    p.referrer = p.referrer || tab.url;
  }
  try {
    if (!/^https?:/i.test(p.url)) throw new Error("no cookies for this scheme");
    const cs = await chrome.cookies.getAll({ url: p.url });
    if (cs.length) p.cookies = cs.map(c => `${c.name}=${c.value}`).join("; ");
  } catch (e) { /* ignore */ }
  return p;
}

async function sendToApp(payload, tab, path = "/add") {
  await ready;
  if (!settings.enabled) throw new Error("ADM integration is switched off");
  // Usually we know ADM is there: send straight away (one request instead of four).
  const prep = path === "/add" ? enrich(payload, tab) : Promise.resolve(Object.assign(payload, { userAgent: navigator.userAgent },
    tab ? { pageUrl: tab.url, referrer: tab.url } : {}));
  if (!fresh()) {
    let st = await checkClient(true);
    if (!st.online) throw new Error("ADM is not running. Start ADM and try again.");
    if (!st.approved) {
      st = await checkClient(true, true);
      if (!st.approved) throw new Error("Allow this extension in the ADM window first.");
    }
  }
  await prep;
  try {
    const r = await api(path, payload, 8000);
    client.checked = Date.now();
    return r;
  } catch (e) {
    if (e.status === 401) { // approval was removed in ADM: ask again, then retry once
      client.approved = false;
      const st = await checkClient(true, true);
      if (st.approved) return api(path, payload, 8000);
      throw new Error("Allow this extension in the ADM window first.");
    }
    if (!e.status) { // no answer at all
      client.online = false; client.checked = 0; saveClient();
      throw new Error("ADM is not running. Start ADM and try again.");
    }
    throw e;
  }
}

function notify(msg) {
  chrome.notifications.create({ type: "basic", iconUrl: "icons/icon128.png", title: "Art Download Manager", message: String(msg) });
}

// ---------------------------------------------------------------------------
// 1) take over browser downloads
// ---------------------------------------------------------------------------
function extOf(s) {
  try {
    const p = new URL(s).pathname;
    const m = /\.([a-z0-9]{1,6})$/i.exec(decodeURIComponent(p));
    return m ? m[1].toLowerCase() : "";
  } catch (e) {
    const m = /\.([a-z0-9]{1,6})$/i.exec(s || "");
    return m ? m[1].toLowerCase() : "";
  }
}

function shouldCapture(item) {
  const url = item.finalUrl || item.url;
  if (!/^https?:/i.test(url)) return false;               // blob:, data:, file: stay in the browser
  if (settings.neverSites.includes(admHost(url)) || settings.neverSites.includes(admHost(item.referrer || ""))) return false;
  const size = item.totalBytes > 0 ? item.totalBytes : item.fileSize;
  if (size > 0 && size < settings.minKB * 1024) return false;
  const exts = settings.captureExts;
  const e1 = extOf(item.filename || ""), e2 = extOf(url);
  if ((e1 && exts.includes(e1)) || (e2 && exts.includes(e2))) return true;
  const mime = (item.mime || "").toLowerCase();
  if (mime.startsWith("video/") || mime.startsWith("audio/")) return true;
  if (["application/zip", "application/x-zip-compressed", "application/x-rar-compressed", "application/vnd.rar",
       "application/x-7z-compressed", "application/x-msdownload", "application/x-msi", "application/pdf",
       "application/x-iso9660-image", "application/gzip", "application/vnd.android.package-archive"].includes(mime)) return true;
  if (mime === "application/octet-stream" && !e1 && !e2) return true;
  return false;
}

chrome.downloads.onCreated.addListener(async (item) => {
  await ready;
  if (!settings.enabled || !settings.intercept) return;
  if (item.byExtensionId === chrome.runtime.id) return;
  const url = item.finalUrl || item.url;
  if (bypass.has(url)) { bypass.delete(url); return; }
  if (item.state !== "in_progress" || !shouldCapture(item)) return;
  // Take it over at once when we know ADM is there, so the browser's own download
  // (and its "Save as" box) barely shows. Otherwise check first.
  if (!fresh()) {
    const st = await checkClient();
    if (!st.online || !st.approved) return;                // app not there: the browser keeps the download
  }
  const tabP = chrome.tabs.query({ active: true, lastFocusedWindow: true }).then((t) => t[0] || null, () => null);
  try {
    await chrome.downloads.cancel(item.id);
    chrome.downloads.erase({ id: item.id }).catch(() => {});
  } catch (e) { return; }
  const tab = await tabP;
  try {
    const name = (item.filename || "").split(/[\\/]/).pop();
    await sendToApp({ url, filename: name, referrer: item.referrer || "", intercepted: true }, tab);
  } catch (e) {
    bypass.add(url);                                          // give it back to the browser
    chrome.downloads.download({ url });
  }
});

// ---------------------------------------------------------------------------
// 2) context menus
// ---------------------------------------------------------------------------
function buildMenus() {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({ id: "adm-link", title: "Download with ADM", contexts: ["link"] });
    chrome.contextMenus.create({ id: "adm-media", title: "Download video/audio with ADM", contexts: ["video", "audio"] });
    chrome.contextMenus.create({ id: "adm-image", title: "Download image with ADM", contexts: ["image"] });
    chrome.contextMenus.create({ id: "adm-all", title: "Download all links with ADM", contexts: ["page", "selection"] });
  });
}
chrome.runtime.onInstalled.addListener(async () => {
  buildMenus();
  await loadSettings();
  checkClient(true, true);
});
chrome.runtime.onStartup.addListener(() => { buildMenus(); checkClient(true); });

chrome.contextMenus.onClicked.addListener(async (info, tab) => {
  try {
    if (info.menuItemId === "adm-link") {
      const isMagnet = /^magnet:/i.test(info.linkUrl || "");
      await sendToApp({ url: info.linkUrl, referrer: info.pageUrl, title: isMagnet ? "" : info.selectionText || "",
        kind: isMagnet ? "torrent" : undefined }, tab);
    } else if (info.menuItemId === "adm-image") {
      await sendToApp({ url: info.srcUrl, referrer: info.pageUrl }, tab);
    } else if (info.menuItemId === "adm-media") {
      const src = info.srcUrl || "";
      if (/^https?:/i.test(src) && !/^blob:/i.test(src)) {
        await sendToApp({ url: src, kind: kindOf(src, ""), referrer: info.frameUrl || info.pageUrl, isMedia: true }, tab);
      } else {
        const entries = await entriesForTab(tab.id, "", false);
        const pick = entries.find(e => !e.drm && e.media);
        if (!pick) throw new Error(entries.some(e => e.drm) ? "This video is DRM-protected." : "No downloadable stream found yet. Play the video for a few seconds and try again.");
        await downloadEntry(pick, tab);
      }
    } else if (info.menuItemId === "adm-all") {
      const res = await chrome.tabs.sendMessage(tab.id, { type: "collectLinks", selectionOnly: !!info.selectionText }, { frameId: 0 });
      if (!res || !res.links.length) throw new Error("No links found on this page.");
      await sendToApp({ links: res.links }, tab, "/batch");
    }
  } catch (e) {
    notify(e.message || e);
  }
});

// ---------------------------------------------------------------------------
// 3) media sniffer
// ---------------------------------------------------------------------------
function kindOf(url, ct) {
  ct = (ct || "").toLowerCase();
  let path = "", query = "";
  try { const u = new URL(url); path = u.pathname.toLowerCase(); query = u.search.toLowerCase(); } catch (e) { return null; }
  if (ct.includes("mpegurl") || /\.m3u8?($|[/;,])/.test(path) || /\.m3u8($|[&#])/.test(query)) return "hls";
  if (ct.includes("dash+xml") || /\.mpd($|[/;,])/.test(path) || /\.mpd($|[&#])/.test(query)) return "dash";
  if (SEGMENT_EXT.test(path) || ct === "video/mp2t" || ct === "video/iso.segment") return null;
  if (ct.startsWith("video/") || ct.startsWith("audio/") || MEDIA_EXT.test(path)) return "http";
  return null;
}

// A response that may be a playlist under another name (e.g. master.txt sent as text/plain).
// These are only kept if the playlist text itself starts with #EXTM3U.
const MAYBE_PLAYLIST = /\/(master|index|playlist|manifest|chunklist|video)[^/]*\.(txt|json|php)?$|\.txt$/i;
function maybePlaylist(url, ct, type, size) {
  if (type !== "xmlhttprequest" || (size > 512 * 1024)) return false;
  if (!["", "text/plain", "application/octet-stream", "binary/octet-stream", "text/html"].includes(ct.toLowerCase())) return false;
  try { return MAYBE_PLAYLIST.test(new URL(url).pathname); } catch (e) { return false; }
}

function isFragment(url) {
  try {
    const q = new URL(url).searchParams;
    return q.has("range") || q.has("sq") || q.has("bytestart") || /\/(seg|chunk|frag)[-_]?\d+/i.test(url);
  } catch (e) { return false; }
}

chrome.webRequest.onSendHeaders.addListener((d) => {
  if (d.tabId < 0) return;
  const h = {};
  for (const x of d.requestHeaders || []) {
    const k = x.name.toLowerCase();
    if (KEEP_HEADERS.includes(k)) h[k] = x.value;
  }
  reqHeaders.set(d.requestId, h);
  if (reqHeaders.size > 400) reqHeaders.delete(reqHeaders.keys().next().value);
}, { urls: ["<all_urls>"], types: ["media", "xmlhttprequest", "other", "object"] }, ["requestHeaders", "extraHeaders"]);

chrome.webRequest.onHeadersReceived.addListener((d) => {
  const headers = reqHeaders.get(d.requestId) || {};
  reqHeaders.delete(d.requestId);
  if (d.tabId < 0 || d.statusCode >= 400 || !settings.enabled) return;
  const get = (n) => (d.responseHeaders.find(h => h.name.toLowerCase() === n) || {}).value || "";
  const ct = get("content-type").split(";")[0].trim();
  let size = parseInt(get("content-length") || "0", 10);
  const cr = get("content-range");
  if (cr && cr.includes("/")) size = parseInt(cr.split("/")[1], 10) || size;
  let kind = kindOf(d.url, ct), guessed = false;
  if (!kind && maybePlaylist(d.url, ct, d.type, size)) { kind = "hls"; guessed = true; }
  if (!kind) return;
  if (kind === "http" && (isFragment(d.url) || (size > 0 && size < 300 * 1024))) return;
  addMedia(d.tabId, { url: d.url, kind, size, ct, frameUrl: d.initiator || "", headers, ts: Date.now(), guessed });
}, { urls: ["<all_urls>"], types: ["media", "xmlhttprequest", "other", "object"] }, ["responseHeaders"]);

// Media seen per tab: kept in memory (fast) and copied to session storage (survives
// the service worker being stopped). Players request the same playlist over and
// over; those repeats are now dropped without touching storage.
const mediaMem = new Map();        // tabId -> list
const mediaSeen = new Map();       // tabId -> Set of urls (including ones in flight)
const mediaLocks = new Map();
async function tabMedia(tabId) {
  let list = mediaMem.get(tabId);
  if (!list) {
    const key = "media_" + tabId;
    list = (await chrome.storage.session.get(key))[key] || [];
    if (!mediaMem.has(tabId)) mediaMem.set(tabId, list); else list = mediaMem.get(tabId);
  }
  return list;
}
function forgetTab(tabId) {
  mediaMem.set(tabId, []); mediaSeen.delete(tabId); // empty, not unloaded: don't read back the old list
  if (mediaMem.size > 200) mediaMem.delete(mediaMem.keys().next().value);
  chrome.storage.session.remove("media_" + tabId).catch(() => {});
}
async function addMedia(tabId, m) {
  let seen = mediaSeen.get(tabId);
  if (!seen) mediaSeen.set(tabId, (seen = new Set()));
  if (seen.has(m.url)) return;
  seen.add(m.url);
  if (seen.size > 300) seen.delete(seen.values().next().value);
  // serialise per tab so concurrent requests don't overwrite each other
  const prev = mediaLocks.get(tabId) || Promise.resolve();
  const next = prev.then(async () => {
    const key = "media_" + tabId;
    const cur = await tabMedia(tabId);
    if (cur.some(x => x.url === m.url)) return;
    if (m.kind === "hls") {
      // Peek at the playlist to spot master playlists and DRM. This request comes from the
      // extension, without the page's Referer, so many video hosts refuse it (403 or an
      // error page). That says nothing about the stream: keep it, and ADM checks it later
      // with the page's own headers. Only a name-based guess needs the peek to succeed.
      let txt = "", ok = false;
      try {
        const r = await fetch(m.url, { credentials: "include", cache: "no-store" });
        ok = r.ok;
        if (ok) txt = (await r.text()).slice(0, 256 * 1024);
      } catch (e) { /* network or CORS refusal: keep it */ }
      const isPl = txt.trimStart().startsWith("#EXTM3U");
      if (isPl) {
        m.master = txt.includes("#EXT-X-STREAM-INF");
        const key2 = /#EXT-X-(SESSION-)?KEY:[^\n]*METHOD=SAMPLE-AES/i.test(txt) || /KEYFORMAT="?(com\.widevine|com\.microsoft\.playready|com\.apple\.streamingkeydelivery)/i.test(txt);
        if (key2) m.drm = "DRM";
      } else if (ok && txt && !/mpegurl/i.test(m.ct)) {
        return;                                                  // readable, and not a playlist
      } else if (m.guessed) {
        // refused to us: ADM can check it with the page's own headers
        const st = await checkClient();
        if (!st.online || !st.approved) return;
        try {
          const p = await probe(m);
          if (!p || !(p.variants || []).length) return;
          m.master = !!p.master;
          if (p.drm) m.drm = p.drm;
        } catch (e) { return; }
      } else {
        m.unverified = true;
        m.master = /master|playlist\.m3u8/i.test(m.url);
      }
    }
    cur.push(m);
    while (cur.length > 40) cur.shift();
    updateBadge(tabId, cur);
    await chrome.storage.session.set({ [key]: cur });
  }).catch(() => {});
  mediaLocks.set(tabId, next);
  return next;
}

async function getTabMedia(tabId) {
  await (mediaLocks.get(tabId) || Promise.resolve());
  return (await tabMedia(tabId)).slice();
}

function updateBadge(tabId, list) {
  const n = visibleMedia(list).length;
  chrome.action.setBadgeBackgroundColor({ tabId, color: "#2b59c3" }).catch(() => {});
  chrome.action.setBadgeText({ tabId, text: n ? String(n) : "" }).catch(() => {});
}

function visibleMedia(list) {
  const masters = list.filter(m => m.kind === "hls" && m.master);
  return list.filter(m => {
    if (m.kind === "hls" && !m.master && masters.length) return false;   // variant of a master we already have
    return true;
  });
}

chrome.tabs.onRemoved.addListener((tabId) => { forgetTab(tabId); mediaMem.delete(tabId); });
// A new page in the tab clears its media list. Only a real page load counts: players and
// ad scripts often change the address in place (history.pushState, #hash), and that used
// to wipe the list of what the player had already loaded.
chrome.webRequest.onBeforeRequest.addListener((d) => {
  if (d.tabId < 0) return;
  forgetTab(d.tabId);
  chrome.action.setBadgeText({ tabId: d.tabId, text: "" }).catch(() => {});
}, { urls: ["<all_urls>"], types: ["main_frame"] });

// ---------------------------------------------------------------------------
// building the list shown in the panel / popup
// ---------------------------------------------------------------------------
async function probe(m) {
  const c = probeCache.get(m.url);
  if (c && Date.now() - c.t < 120000) return c.res;
  const res = await api("/probe", { url: m.url, kind: m.kind, headers: m.headers || {}, userAgent: navigator.userAgent,
                                    referrer: m.headers && m.headers.referer || m.frameUrl }, 10000);
  if (probeCache.size > 50) probeCache.delete(probeCache.keys().next().value);
  probeCache.set(m.url, { t: Date.now(), res });
  return res;
}

async function entriesForTab(tabId, src, pageDrm) {
  let list = visibleMedia(await getTabMedia(tabId));
  if (src && /^https?:/i.test(src) && !list.some(m => m.url === src)) {
    list.push({ url: src, kind: kindOf(src, "") || "http", size: 0, ts: Date.now(), headers: {} });
  }
  list = list.slice(-8).reverse();                       // newest first
  const st = await checkClient();
  // streams are checked by ADM all at once, not one after another
  const groups = await Promise.all(list.map(async (m) => {
    if (m.drm) return [{ label: "Protected stream (DRM) - can't be downloaded", drm: true }];
    if (m.kind === "http") {
      const ext = (extOf(m.url) || (m.ct || "").split("/")[1] || "file").toUpperCase();
      return [{ label: `${ext}  ${admFmtSize(m.size)}`.trim(), media: m }];
    }
    if (st.online && st.approved) {
      try {
        const p = await probe(m);
        if (p.drm) return [{ label: `Protected (${p.drm}) - can't be downloaded`, drm: true }];
        const vs = (p.variants || []).map((v) => ({ label: `${v.label}  ·  ${m.kind.toUpperCase()}${p.live ? " LIVE" : ""}`, media: m, variant: v.id, parts: p.parts }));
        if (vs.length) return vs;
      } catch (e) { /* fall through to a plain entry */ }
    }
    return [{ label: `${m.kind.toUpperCase()} stream`, media: m }];
  }));
  // variant playlists that a probed master already covers are not listed twice
  const covered = new Set(groups.flat().flatMap((e) => e.parts || []));
  const out = groups.flat().filter((e) => !(e.media && covered.has(e.media.url) && !e.parts)).map(({ parts, ...e }) => e);
  if (pageDrm && !out.some(e => e.media)) out.push({ label: "This video is DRM-protected", drm: true });
  return out;
}

async function downloadEntry(entry, tab) {
  const m = entry.media;
  const referrer = (m.headers && m.headers.referer) || m.frameUrl || (tab && tab.url) || "";
  const headers = Object.assign({}, m.headers || {});
  return sendToApp({ url: m.url, kind: m.kind, variant: entry.variant || "", headers, referrer,
                     title: tab ? tab.title : "", isMedia: true }, tab);
}

// ---------------------------------------------------------------------------
// messages from content script / popup
// ---------------------------------------------------------------------------
chrome.runtime.onMessage.addListener((msg, sender, reply) => {
  (async () => {
    await ready;
    const tabId = msg.tabId || (sender.tab && sender.tab.id);
    const tab = sender.tab || (tabId ? await chrome.tabs.get(tabId).catch(() => null) : null);
    switch (msg.type) {
      case "status":
        return { client: await checkClient(!!msg.force), settings };
      case "connect":
        return { client: await checkClient(true, true) };
      case "getMedia":
        return { client: await checkClient(), entries: await entriesForTab(tabId, msg.src || "", !!msg.drm) };
      case "download":
        await downloadEntry(msg.entry, tab);
        return { ok: true };
      case "downloadAll": {
        const res = await chrome.tabs.sendMessage(tabId, { type: "collectLinks" }, { frameId: 0 });
        if (!res || !res.links.length) throw new Error("No links found on this page.");
        await sendToApp({ links: res.links }, tab, "/batch");
        return { ok: true, count: res.links.length };
      }
      case "panelSettings": {
        const c = await checkClient();
        return { panel: settings.enabled && settings.panel && !settings.panelOffSites.includes(msg.host),
                 magnets: settings.enabled && settings.magnets !== false && c.online && c.approved };
      }
      case "magnet":
        await sendToApp({ url: msg.url, kind: "torrent", referrer: tab ? tab.url : "" }, tab);
        return { ok: true };
      case "hidePanelOnSite": {
        const list = Array.from(new Set([...(settings.panelOffSites || []), msg.host]));
        await admSaveSettings({ panelOffSites: list });
        return { ok: true };
      }
      default:
        return { error: "unknown message" };
    }
  })().then(reply, (e) => reply({ error: e.message || String(e) }));
  return true;
});
