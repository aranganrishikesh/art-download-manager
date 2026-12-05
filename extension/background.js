/* Art Download Manager (ADM) extension: service worker.
 *  - takes over browser downloads and hands them to the ADM app
 *  - context menu "Download with ADM"
 *  - sniffs media requests (mp4/webm/mp3, HLS .m3u8, DASH .mpd) per tab for the video panel and popup
 *  - sends magnet: links and .torrent files to ADM's peer-to-peer downloader
 *  - talks to the app on http://127.0.0.1:<port>
 */
importScripts("common.js");

let settings = Object.assign({}, ADM_DEFAULTS);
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
loadSettings();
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
  if (!force && !interactive && Date.now() - client.checked < 5000) return client;
  try {
    const ping = await api("/ping", undefined, 1500);
    client.online = ping.app === "ADM";
    client.version = ping.version || "";
    const cfg = await api("/config", undefined, 1500);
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
  return client;
}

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
  if (!settings.enabled) throw new Error("ADM integration is switched off");
  let st = await checkClient(true);
  if (!st.online) throw new Error("ADM is not running. Start ADM and try again.");
  if (!st.approved) {
    st = await checkClient(true, true);
    if (!st.approved) throw new Error("Allow this extension in the ADM window first.");
  }
  if (path === "/add") await enrich(payload, tab);
  else {
    payload.userAgent = navigator.userAgent;
    if (tab) { payload.pageUrl = tab.url; payload.referrer = tab.url; }
  }
  try {
    return await api(path, payload, 8000);
  } catch (e) {
    if (e.status === 401) { client.approved = false; }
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
  if (!settings.enabled || !settings.intercept) return;
  if (item.byExtensionId === chrome.runtime.id) return;
  const url = item.finalUrl || item.url;
  if (bypass.has(url)) { bypass.delete(url); return; }
  if (item.state !== "in_progress" || !shouldCapture(item)) return;
  const st = await checkClient();
  if (!st.online || !st.approved) return;                  // app not there: the browser keeps the download
  try {
    await chrome.downloads.cancel(item.id);
    await chrome.downloads.erase({ id: item.id });
  } catch (e) { return; }
  let tab = null;
  try { [tab] = await chrome.tabs.query({ active: true, lastFocusedWindow: true }); } catch (e) { /* */ }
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
chrome.runtime.onStartup.addListener(buildMenus);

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
  let path = "";
  try { path = new URL(url).pathname.toLowerCase(); } catch (e) { return null; }
  if (ct.includes("mpegurl") || path.endsWith(".m3u8") || path.endsWith(".m3u")) return "hls";
  if (ct.includes("dash+xml") || path.endsWith(".mpd")) return "dash";
  if (SEGMENT_EXT.test(path) || ct === "video/mp2t" || ct === "video/iso.segment") return null;
  if (ct.startsWith("video/") || ct.startsWith("audio/") || MEDIA_EXT.test(path)) return "http";
  return null;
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
  const kind = kindOf(d.url, ct);
  if (!kind) return;
  let size = parseInt(get("content-length") || "0", 10);
  const cr = get("content-range");
  if (cr && cr.includes("/")) size = parseInt(cr.split("/")[1], 10) || size;
  if (kind === "http" && (isFragment(d.url) || (size > 0 && size < 300 * 1024))) return;
  addMedia(d.tabId, { url: d.url, kind, size, ct, frameUrl: d.initiator || "", headers, ts: Date.now() });
}, { urls: ["<all_urls>"], types: ["media", "xmlhttprequest", "other", "object"] }, ["responseHeaders"]);

const mediaLocks = new Map();
async function addMedia(tabId, m) {
  // serialise per tab so concurrent requests don't overwrite each other
  const prev = mediaLocks.get(tabId) || Promise.resolve();
  const next = prev.then(async () => {
    const key = "media_" + tabId;
    const cur = (await chrome.storage.session.get(key))[key] || [];
    if (cur.some(x => x.url === m.url)) return;
    if (m.kind === "hls") {
      try {
        const r = await fetch(m.url, { credentials: "include", cache: "no-store" });
        const txt = await r.text();
        if (!txt.trimStart().startsWith("#EXTM3U")) return;        // not really a playlist
        m.master = txt.includes("#EXT-X-STREAM-INF");
        const key2 = /#EXT-X-(SESSION-)?KEY:[^\n]*METHOD=SAMPLE-AES/i.test(txt) || /KEYFORMAT="?(com\.widevine|com\.microsoft\.playready|com\.apple\.streamingkeydelivery)/i.test(txt);
        if (key2) m.drm = "DRM";
      } catch (e) { /* keep it, the app will try */ }
    }
    cur.push(m);
    while (cur.length > 40) cur.shift();
    await chrome.storage.session.set({ [key]: cur });
    updateBadge(tabId, cur);
  }).catch(() => {});
  mediaLocks.set(tabId, next);
  return next;
}

async function getTabMedia(tabId) {
  const key = "media_" + tabId;
  return (await chrome.storage.session.get(key))[key] || [];
}

function updateBadge(tabId, list) {
  const n = visibleMedia(list).length;
  chrome.action.setBadgeBackgroundColor({ tabId, color: "#1f6feb" }).catch(() => {});
  chrome.action.setBadgeText({ tabId, text: n ? String(n) : "" }).catch(() => {});
}

function visibleMedia(list) {
  const masters = list.filter(m => m.kind === "hls" && m.master);
  return list.filter(m => {
    if (m.kind === "hls" && !m.master && masters.length) return false;   // variant of a master we already have
    return true;
  });
}

chrome.tabs.onRemoved.addListener((tabId) => chrome.storage.session.remove("media_" + tabId));
chrome.tabs.onUpdated.addListener((tabId, info) => {
  if (info.status === "loading" && info.url) {
    chrome.storage.session.remove("media_" + tabId);
    chrome.action.setBadgeText({ tabId, text: "" }).catch(() => {});
  }
});

// ---------------------------------------------------------------------------
// building the list shown in the panel / popup
// ---------------------------------------------------------------------------
async function probe(m) {
  const c = probeCache.get(m.url);
  if (c && Date.now() - c.t < 120000) return c.res;
  const res = await api("/probe", { url: m.url, kind: m.kind, headers: m.headers || {}, userAgent: navigator.userAgent,
                                    referrer: m.headers && m.headers.referer || m.frameUrl }, 15000);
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
  const out = [];
  for (const m of list) {
    if (m.drm) { out.push({ label: "Protected stream (DRM) - can't be downloaded", drm: true }); continue; }
    if (m.kind === "http") {
      const ext = (extOf(m.url) || (m.ct || "").split("/")[1] || "file").toUpperCase();
      out.push({ label: `${ext}  ${admFmtSize(m.size)}`.trim(), media: m });
      continue;
    }
    if (st.online && st.approved) {
      try {
        const p = await probe(m);
        if (p.drm) { out.push({ label: `Protected (${p.drm}) - can't be downloaded`, drm: true }); continue; }
        for (const v of p.variants || []) {
          out.push({ label: `${v.label}  ·  ${m.kind.toUpperCase()}${p.live ? " LIVE" : ""}`, media: m, variant: v.id });
        }
        continue;
      } catch (e) { /* fall through to a plain entry */ }
    }
    out.push({ label: `${m.kind.toUpperCase()} stream`, media: m });
  }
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
