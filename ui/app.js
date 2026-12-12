"use strict";
/* ADM app window. Talks to the local ADM process through /api (token-protected). */

const qs = new URLSearchParams(location.search);
const TOKEN = qs.get("t") || sessionStorage.getItem("admToken") || "";
if (qs.get("t")) {
  sessionStorage.setItem("admToken", TOKEN);
  history.replaceState(null, "", location.pathname + location.hash); // keep the token out of the address
}

// ---------------------------------------------------------------- helpers
const FEEDBACK_URL = "https://github.com/aranganrishikesh/art-download-manager/issues/new/choose";
const $ = (s, r = document) => r.querySelector(s);
function h(tag, attrs = {}, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k === "class") e.className = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else if (k === "html") e.innerHTML = v; // only used with our own constant SVG
    else e.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids.flat()) if (k != null && k !== false) e.append(k.nodeType ? k : String(k));
  return e;
}
async function api(path, body) {
  const opt = { headers: { "X-ADM-Token": TOKEN }, cache: "no-store" };
  if (body !== undefined) { opt.method = "POST"; opt.headers["Content-Type"] = "application/json"; opt.body = JSON.stringify(body); }
  const r = await fetch("/api/" + path, opt);
  const j = await r.json().catch(() => ({}));
  if (body !== undefined && path !== "probe") kick(); // show the effect of an action at once
  if (!r.ok) throw new Error(j.error || "HTTP " + r.status);
  return j;
}
function fmtSize(n) {
  if (n == null || n < 0) return "";
  const u = ["B", "KB", "MB", "GB", "TB"]; let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return i ? n.toFixed(n < 10 ? 2 : 1) + " " + u[i] : n + " B";
}
const fmtSpeed = (b) => (b > 0 ? fmtSize(b) + "/s" : "");
function fmtEta(s) {
  if (s == null || s < 0 || !isFinite(s)) return "";
  s = Math.round(s);
  if (s >= 86400) return `${Math.floor(s / 86400)}d ${Math.floor((s % 86400) / 3600)}h`;
  if (s >= 3600) return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
  if (s >= 60) return `${Math.floor(s / 60)}m ${s % 60}s`;
  return s + "s";
}
function fmtDate(sec) {
  if (!sec) return "";
  const d = new Date(sec * 1000), now = new Date();
  const t = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return d.toDateString() === now.toDateString() ? "Today " + t : d.toLocaleDateString() + " " + t;
}
const ext = (n) => ((/\.([a-z0-9]{1,5})$/i.exec(n || "") || [])[1] || "").toUpperCase();
function statusText(it) {
  switch (it.status) {
    case "downloading": return it.size > 0 ? (it.progress * 100).toFixed(1) + "%" : "Downloading";
    case "connecting": return "Connecting…";
    case "merging": return "Merging…";
    case "queued": return "Queued";
    case "paused": return it.size > 0 && it.downloaded > 0 ? `Paused ${(it.progress * 100).toFixed(0)}%` : "Paused";
    case "complete": return "Complete";
    case "error": return "Error";
    case "seeding": return "Seeding";
  }
  return it.status;
}
const isActive = (s) => s === "connecting" || s === "downloading" || s === "merging";
const isRunning = (s) => isActive(s) || s === "seeding";
const isTorrent = (it) => it.kind === "torrent";
function copyText(text, msg) {
  navigator.clipboard.writeText(text).then(() => toast(msg || "Copied"), () => {
    const ta = h("textarea", {}, text); document.body.append(ta); ta.select(); document.execCommand("copy"); ta.remove(); toast(msg || "Copied");
  });
}
function toast(msg, err) {
  const t = h("div", { class: "toast" + (err ? " err" : "") }, msg);
  $("#toasts").append(t);
  setTimeout(() => t.remove(), err ? 6000 : 3000);
}
async function guarded(fn) {
  try { return await fn(); } catch (e) { toast(e.message, true); }
}

const ICONS = {
  add: '<path d="M12 5v14M5 12h14"/>',
  resume: '<path d="M7 5l12 7-12 7z"/>',
  pause: '<path d="M8 5v14M16 5v14"/>',
  stopall: '<rect x="6" y="6" width="12" height="12" rx="2"/>',
  del: '<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/>',
  done: '<path d="M4 12l5 5L20 6"/>',
  options: '<circle cx="12" cy="12" r="3"/><path d="M12 2v3M12 19v3M2 12h3M19 12h3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M4.9 19.1L7 17M17 7l2.1-2.1"/>',
  sched: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  queue: '<path d="M4 6h10M4 12h10M4 18h6M17 14l4 3-4 3z"/>',
  qstop: '<path d="M4 6h10M4 12h10M4 18h6"/><rect x="16" y="14" width="6" height="6" rx="1"/>',
  speed: '<path d="M4 16a8 8 0 1 1 16 0"/><path d="M12 16l4-5"/>',
  plug: '<path d="M9 7V3M15 7V3M7 7h10v4a5 5 0 0 1-10 0zM12 16v5"/>',
  share: '<circle cx="6" cy="12" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="18" cy="18" r="2.5"/><path d="M8.2 10.9l7.6-3.8M8.2 13.1l7.6 3.8"/>',
  torrent: '<path d="M12 3v12M7 10l5 5 5-5"/><path d="M4 19h16"/>',
  search: '<circle cx="11" cy="11" r="6.5"/><path d="M20 20l-4.2-4.2"/>',
  all: '<rect x="4" y="4" width="16" height="16" rx="3"/><path d="M8 9h8M8 13h8M8 17h5"/>',
  active: '<path d="M12 4v11M7 10l5 5 5-5"/><path d="M5 20h14"/>',
  unfinished: '<circle cx="12" cy="12" r="8.5"/><path d="M12 7v5l3 2"/>',
  finished: '<circle cx="12" cy="12" r="8.5"/><path d="M8.5 12.2l2.4 2.4 4.6-4.9"/>',
  seeding: '<path d="M12 20V9M7 13l5-5 5 5"/><path d="M5 4h14"/>',
};
const svg = (name) => `<svg viewBox="0 0 24 24">${ICONS[name]}</svg>`;

// ---------------------------------------------------------------- state
const S = { items: [], settings: {}, status: {}, cats: [], sel: new Set(), cat: "All", sort: { col: "created", dir: -1 }, lastClick: null, q: "", tag: "" };
const byId = (id) => S.items.find((i) => i.id === id);
const selected = () => S.items.filter((i) => S.sel.has(i.id));

// ---------------------------------------------------------------- main window
const COLS = [
  { k: "filename", t: "File name", w: "31%" }, { k: "size", t: "Size", w: "9%", r: 1 }, { k: "status", t: "Status", w: "18%" },
  { k: "eta", t: "Time left", w: "8%", r: 1 }, { k: "speed", t: "Speed", w: "10%", r: 1 }, { k: "last_try", t: "Last try", w: "13%" },
  { k: "description", t: "Description", w: "11%" },
];

function buildToolbar() {
  const tb = $("#toolbar");
  const B = (icon, label, act, cls, tip) => h("button", { class: "tb " + (cls || ""), "data-act": act, title: tip || label, "aria-label": tip || label, html: svg(icon) + `<span>${label}</span>` });
  const search = h("input", { type: "text", placeholder: "Search downloads", "aria-label": "Search downloads", spellcheck: "false" });
  search.addEventListener("input", () => { S.q = search.value.trim().toLowerCase(); render(); });
  search.addEventListener("keydown", (e) => { if (e.key === "Escape") { search.value = ""; S.q = ""; render(); search.blur(); } });
  tb.append(
    B("add", "Add URL", "add", "primary", "Add a download (Ctrl+N)"),
    B("resume", "Resume", "resume"), B("pause", "Stop", "pause"), B("stopall", "Stop all", "stopall", "icon", "Stop all downloads"),
    h("div", { class: "tb-sep" }),
    B("del", "Delete", "delete", "danger icon", "Remove from list (Del)"), B("done", "Clear finished", "delcompleted", "icon", "Remove finished downloads from the list"),
    h("div", { class: "tb-sep" }),
    B("queue", "Start queue", "startqueue", "icon"), B("qstop", "Stop queue", "stopqueue", "icon"),
    B("sched", "Scheduler", "scheduler", "icon"), B("speed", "Speed limit", "speed", "icon"),
    h("div", { class: "tb-sep" }),
    B("share", "Share", "share", "", "Share a file with others (peer-to-peer)"),
    h("div", { class: "spacer" }),
    h("div", { class: "search", html: svg("search") }, search),
    B("plug", "Browser", "extension", "icon", "Connect your browser"),
    B("options", "Options", "options", "icon"),
  );
  S.searchEl = search;
  const tr = $("#thead");
  for (const c of COLS) tr.append(h("th", { class: c.r ? "r" : "", style: `width:${c.w}`, "data-col": c.k }, c.t));
  tr.addEventListener("click", (e) => {
    const k = e.target.closest("th")?.dataset.col; if (!k) return;
    S.sort = { col: k, dir: S.sort.col === k ? -S.sort.dir : 1 };
    render();
  });
}

function visibleItems() {
  let list = S.items;
  const c = S.cat;
  if (c === "Unfinished") list = list.filter((i) => i.status !== "complete");
  else if (c === "Finished") list = list.filter((i) => i.status === "complete");
  else if (c === "Active") list = list.filter((i) => isActive(i.status) || i.status === "queued");
  else if (c === "Seeding") list = list.filter((i) => i.status === "seeding");
  else if (c === "Torrents") list = list.filter(isTorrent);
  else if (c !== "All") list = list.filter((i) => i.category === c);
  if (S.q) list = list.filter((i) => (i.filename + " " + i.url + " " + (i.description || "")).toLowerCase().includes(S.q));
  const { col, dir } = S.sort;
  const key = (i) => col === "status" ? i.status + (1 - i.progress) : col === "eta" ? (i.eta < 0 ? 1e12 : i.eta) : i[col] ?? "";
  return [...list].sort((a, b) => { const x = key(a), y = key(b); return (x > y ? 1 : x < y ? -1 : 0) * dir; });
}

let sidebarKey = "";
function renderSidebar() {
  const sb = $("#sidebar");
  const count = (f) => S.items.filter(f).length;
  const rows = [
    ["All", "All downloads", count(() => true), null, false, "all"],
    ...S.cats.map((c) => [c, c, count((i) => i.category === c), `var(--c-${c})`, true]),
    ["Active", "Downloading", count((i) => isActive(i.status) || i.status === "queued"), null, false, "active"],
    ["Seeding", "Sharing (P2P)", count((i) => i.status === "seeding"), null, false, "seeding"],
    ["Torrents", "Torrents", count(isTorrent), null, false, "torrent"],
    ["Unfinished", "Unfinished", count((i) => i.status !== "complete"), null, false, "unfinished"],
    ["Finished", "Finished", count((i) => i.status === "complete"), null, false, "finished"],
  ];
  const key = S.cat + "|" + rows.map((r) => r[0] + r[2]).join(",");
  if (key === sidebarKey) return; // nothing changed: keep the DOM (and hover state) as it is
  sidebarKey = key;
  sb.replaceChildren(
    h("div", { class: "side-h" }, "Categories"),
    ...rows.slice(0, S.cats.length + 1).map(row),
    h("div", { class: "side-h" }, "Status"),
    ...rows.slice(S.cats.length + 1).map(row),
  );
  function row([id, label, n, color, sub, icon]) {
    return h("div", { class: "cat" + (S.cat === id ? " active" : "") + (sub ? " sub" : ""), title: label, tabindex: 0, role: "button",
      onclick: () => { S.cat = id; render(); }, onkeydown: (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); S.cat = id; render(); } } },
      icon ? h("span", { html: svg(icon), style: "display:contents" }) : h("span", { class: "dot", style: `background:${color}` }),
      h("span", { class: "lbl" }, label), h("span", { class: "n" }, n || ""));
  }
}

const rowEls = new Map();
function renderTable() {
  const items = visibleItems();
  const tb = $("#tbody");
  const keep = new Set(items.map((i) => i.id));
  for (const [id, tr] of rowEls) if (!keep.has(id)) { tr.remove(); rowEls.delete(id); }
  items.forEach((it, idx) => {
    let tr = rowEls.get(it.id);
    if (!tr) {
      tr = h("tr", { "data-id": it.id });
      for (const c of COLS) tr.append(h("td", { class: (c.r ? "r num" : "") }));
      rowEls.set(it.id, tr);
    }
    if (tb.children[idx] !== tr) tb.insertBefore(tr, tb.children[idx] || null);
    tr.classList.toggle("sel", S.sel.has(it.id));
    const td = tr.children;
    const e = isTorrent(it) ? (it.share_source ? "P2P" : "BT") : ext(it.filename) || (it.kind !== "http" ? "MP4" : "FILE");
    const nameKey = it.filename + "|" + it.category;
    if (td[0].dataset.k !== nameKey) {
      td[0].dataset.k = nameKey;
      td[0].replaceChildren(h("div", { class: "fname" }, h("span", { class: "badge", style: `--c:var(--c-${it.category || "General"})` }, e.slice(0, 4)), h("span", { class: "t" }, it.filename)));
      td[0].title = it.filename;
    }
    td[1].textContent = fmtSize(it.size);
    renderStatusCell(td[2], it);
    td[3].textContent = it.status === "downloading" ? fmtEta(it.eta) : "";
    td[4].textContent = isTorrent(it) && isRunning(it.status)
      ? `↓ ${fmtSpeed(it.speed) || "0 B/s"}  ↑ ${fmtSpeed(it.up_speed) || "0 B/s"}` : isActive(it.status) ? fmtSpeed(it.speed) : "";
    td[5].textContent = fmtDate(it.last_try || it.created);
    const desc = it.status === "error" ? it.error : isRunning(it.status) && it.info ? it.info : it.description || it.info || "";
    td[6].textContent = desc; td[6].title = desc;
  });
  const empty = $("#empty");
  empty.hidden = items.length > 0;
  if (!empty.hidden) {
    const mode = S.q ? "search" : S.items.length ? "filter" : "none";
    if (empty.dataset.mode !== mode) {
      empty.dataset.mode = mode;
      if (mode === "none") empty.replaceChildren(h("div", { class: "empty-icon" }), h("h3", {}, "No downloads yet"),
        h("p", {}, "Click a download link in your browser, use Download this video on a player, or paste a link."),
        h("button", { class: "btn primary", onclick: () => addUrlDialog() }, "Add URL"));
      else if (mode === "search") empty.replaceChildren(h("h3", {}, "Nothing matches your search"), h("p", {}, "Search looks at file names, addresses and descriptions."),
        h("button", { class: "btn", onclick: () => { S.searchEl.value = ""; S.q = ""; render(); } }, "Clear search"));
      else empty.replaceChildren(h("h3", {}, "Nothing here"), h("p", {}, "No downloads in this view."), h("button", { class: "btn", onclick: () => { S.cat = "All"; render(); } }, "Show all downloads"));
    }
  }
}

// Status cell: a dot and text, plus (while running or paused part-way) the lane bar.
function renderStatusCell(td, it) {
  const withLane = it.size > 0 && (isActive(it.status) || (it.status === "paused" && it.downloaded > 0));
  let box = td.firstChild;
  if (!box || box.dataset.lane !== String(withLane)) {
    box = h("div", { class: "stat", "data-lane": String(withLane) }, h("div", { class: "line" }, h("i"), h("span")));
    if (withLane) box.append(h("div", { class: "lane" }));
    td.replaceChildren(box);
  }
  td.className = "st-" + it.status;
  box.querySelector(".line span").textContent = statusText(it);
  if (withLane) drawLane(box.lastChild, it);
}

// The lane is the whole file: mint = received, grey = still to fetch, dark tick = a connection receiving.
function drawLane(el, it) {
  const segs = it.kind === "http" && it.conns && it.conns.length && it.size > 0 ? it.conns.filter((c) => c.end >= 0 && c.pos <= c.end) : null;
  if (!segs) {
    el.className = "lane flat";
    let b = el.firstChild;
    if (!b || b.tagName !== "B") { b = h("b"); el.replaceChildren(b); }
    b.style.width = (it.progress * 100).toFixed(2) + "%";
    return;
  }
  el.className = "lane";
  while (el.children.length > segs.length) el.lastChild.remove();
  while (el.children.length < segs.length) el.append(h("u"));
  segs.forEach((c, i) => {
    const u = el.children[i];
    u.style.left = (c.pos / it.size * 100).toFixed(3) + "%";
    u.style.width = Math.max(0.15, (c.end + 1 - c.pos) / it.size * 100).toFixed(3) + "%";
    u.className = c.active ? "on" : "";
  });
}

function renderDetails() {
  const box = $("#details");
  const sel = selected();
  if (sel.length !== 1) { box.hidden = true; box.dataset.id = ""; return; }
  const it = sel[0];
  box.hidden = false;
  if (box.dataset.id !== it.id) {
    box.dataset.id = it.id;
    box.replaceChildren(
      h("div", {},
        h("h4", { id: "dName" }), h("div", { class: "url", id: "dUrl" }),
        h("div", { class: "mapwrap" }, h("canvas", { class: "segmap", id: "dMap", width: 800, height: 14, "aria-label": "Download progress by connection" })),
        h("div", { class: "kv" },
          h("b", {}, "Status"), h("span", { id: "dStatus" }), h("b", {}, "Downloaded"), h("span", { id: "dGot" }),
          h("b", {}, "Transfer rate"), h("span", { id: "dRate" }), h("b", {}, "Resume"), h("span", { id: "dRes" }),
          h("b", { id: "dPeersL" }, ""), h("span", { id: "dPeers" }),
          h("b", {}, "Saved to"), h("span", { id: "dPath", style: "user-select:text;overflow:hidden;text-overflow:ellipsis" }))),
      h("div", {},
        h("div", { class: "actions", id: "dActs" }),
        h("div", { class: "field" }, h("span", {}, "Speed limit for this download (KB/s, 0 = none)"),
          h("div", { class: "row" }, h("input", { type: "number", id: "dLimit", min: 0, step: 50 }),
            h("button", { class: "btn sm", onclick: () => guarded(async () => { await api("action", { action: "speed", ids: [it.id], value: $("#dLimit").value || "0" }); toast("Speed limit set"); }) }, "Apply"))),
        h("div", { class: "conns", id: "dConns" })),
    );
    $("#dLimit").value = it.speed_limit_kbps || 0;
  }
  $("#dLimit").closest(".field").hidden = isTorrent(it) || it.status === "complete"; // P2P limits are global (Options → P2P)
  $("#dName").textContent = it.filename;
  $("#dUrl").textContent = it.url; $("#dUrl").title = it.url;
  const st = $("#dStatus");
  st.className = it.status === "error" ? "err-text" : "";
  st.textContent = it.status === "error" ? it.error : statusText(it) + (isActive(it.status) && it.info ? ` · ${it.info}` : "") + (it.status === "complete" && it.info ? ` · ${it.info}` : "");
  $("#dGot").textContent = `${fmtSize(it.downloaded) || "0 B"}${it.size > 0 ? " of " + fmtSize(it.size) : ""}${it.status === "downloading" && it.eta > 0 ? " · " + fmtEta(it.eta) + " left" : ""}`;
  $("#dRate").textContent = isTorrent(it) && isRunning(it.status) ? `↓ ${fmtSpeed(it.speed) || "0 B/s"}   ↑ ${fmtSpeed(it.up_speed) || "0 B/s"}`
    : isActive(it.status) ? fmtSpeed(it.speed) || "…" : "";
  $("#dRes").textContent = isTorrent(it) ? "Yes (pieces are checked)" : it.kind !== "http" ? "Yes (per segment)" : it.resumable ? "Yes" : it.status === "queued" ? "" : "No";
  $("#dPeersL").textContent = isTorrent(it) ? "Peer-to-peer" : "";
  $("#dPeers").textContent = isTorrent(it) ? `${it.peers || 0} peer${it.peers === 1 ? "" : "s"} (${it.seeds || 0} seed${it.seeds === 1 ? "" : "s"}) · uploaded ${fmtSize(it.uploaded || 0) || "0 B"}${it.size > 0 ? " · ratio " + ((it.uploaded || 0) / it.size).toFixed(2) : ""}` : "";
  $("#dPath").textContent = it.path; $("#dPath").title = it.path;
  const acts = $("#dActs");
  const key = it.status + "|" + !!it.magnet;
  if (acts.dataset.k !== key) {
    acts.dataset.k = key;
    const A = (label, fn, cls) => h("button", { class: "btn sm " + (cls || ""), onclick: fn }, label);
    const done = it.status === "complete" || it.status === "seeding";
    acts.replaceChildren(...[
      done && !it.share_source ? A("Open", () => act("open", [it.id]), "primary") : null,
      it.status === "seeding" ? A("Stop sharing", () => act("pause", [it.id])) : null,
      isTorrent(it) && it.status === "complete" ? A("Share again", () => act("seed", [it.id])) : null,
      done ? null : isActive(it.status) || it.status === "queued" ? A("Pause", () => act("pause", [it.id])) : A("Resume", () => act("resume", [it.id]), "primary"),
      it.magnet ? A("Copy magnet link", () => copyText(it.magnet, "Magnet link copied")) : null,
      it.torrent_file ? A(".torrent file", () => act("torrent-file", [it.id])) : null,
      A("Open folder", () => act("folder", [it.id])),
      A("Properties", () => properties(it.id)),
    ].filter(Boolean));
  }
  const conns = (it.conns || []).filter((c) => c.active);
  $("#dConns").textContent = it.kind === "http" && isActive(it.status) ? `${conns.length} connection${conns.length === 1 ? "" : "s"} receiving data`
    : isTorrent(it) && isRunning(it.status) ? it.info || "" : "";
  drawMap(it);
}

let mapColors = null; // read from CSS once per theme, not on every redraw
function drawMap(it) {
  const c = $("#dMap"); if (!c) return;
  const w = Math.round(c.clientWidth * devicePixelRatio) || 800, hgt = Math.round(14 * devicePixelRatio);
  if (c.width !== w) c.width = w;
  if (c.height !== hgt) c.height = hgt;
  if (!mapColors) {
    const css = getComputedStyle(document.documentElement);
    mapColors = { todo: css.getPropertyValue("--todo"), got: css.getPropertyValue("--got"), cur: css.getPropertyValue("--cursor") };
  }
  const g = c.getContext("2d");
  g.fillStyle = mapColors.todo; g.fillRect(0, 0, w, hgt);
  g.fillStyle = mapColors.got;
  if (it.kind === "http" && it.size > 0 && it.conns && it.conns.length && it.status !== "complete") {
    g.fillRect(0, 0, w, hgt);
    for (const s of it.conns) {
      if (s.end < 0 || s.pos > s.end) continue;
      g.fillStyle = mapColors.todo;
      const x0 = (s.pos / it.size) * w, x1 = ((s.end + 1) / it.size) * w;
      g.fillRect(x0, 0, Math.max(1, x1 - x0), hgt);
      if (s.active) { g.fillStyle = mapColors.cur; g.fillRect(x0, 0, 2 * devicePixelRatio, hgt); }
    }
  } else g.fillRect(0, 0, it.progress * w, hgt);
}

let statusKey = "";
function renderStatus() {
  const st = S.status;
  const lim = S.settings.speed_limit_kbps;
  const connected = (S.settings.approved_origins || []).length > 0;
  const key = JSON.stringify([st.port, st.active, st.queued, fmtSpeed(st.speed), lim, st.queue_running, st.p2p, fmtSpeed(st.up_speed), st.seeding, !!st.ffmpeg, st.version, connected]);
  if (key !== statusKey) {
    statusKey = key;
    $("#statusbar").replaceChildren(...[
      h("span", { class: "pill" + (connected ? "" : " off"), title: `ADM listens for your browser on 127.0.0.1:${st.port}` }, h("i", {}), connected ? "Browser connected" : "Browser not connected"),
      h("span", {}, h("b", {}, String(st.active || 0)), " active, ", h("b", {}, String(st.queued || 0)), " queued"),
      h("span", {}, "↓ ", h("b", {}, fmtSpeed(st.speed) || "0 B/s"), lim ? `  (limit ${lim} KB/s)` : ""),
      h("span", {}, st.queue_running ? "Queue running" : "Queue stopped"),
      st.p2p && st.p2p.running ? h("span", { title: `P2P port ${st.p2p.port}, ${st.p2p.dht_nodes} DHT nodes` }, "↑ ", h("b", {}, fmtSpeed(st.up_speed) || "0 B/s"), st.seeding ? `  sharing ${st.seeding}` : "") : null,
      h("span", { class: "grow" }),
      h("span", { title: st.ffmpeg ? "Videos with separate audio and video are joined into one file" : "Put ffmpeg.exe next to ADM.exe to join audio and video" }, st.ffmpeg ? "ffmpeg ready" : "ffmpeg not found"),
      h("span", {}, "ADM " + (st.version || "")),
      h("a", { href: FEEDBACK_URL, target: "_blank", rel: "noopener", title: "Report a bug or suggest a feature on GitHub" }, "Feedback"),
    ].filter(Boolean));
  }
  const one = selected();
  for (const b of document.querySelectorAll(".tb[data-act]")) {
    const a = b.dataset.act;
    if (a === "resume") b.disabled = !one.some((i) => i.status !== "complete" && !isRunning(i.status));
    if (a === "pause") b.disabled = !one.some((i) => isRunning(i.status) || i.status === "queued");
    if (a === "delete") b.disabled = one.length === 0;
  }
  $("#banner").hidden = (S.settings.approved_origins || []).length > 0 || localStorage.getItem("admHideBanner") === "1";
}

// "system" follows Windows' light/dark setting.
const darkQuery = matchMedia("(prefers-color-scheme: dark)");
function applyTheme(theme) {
  const t = theme === "dark" || theme === "light" ? theme : darkQuery.matches ? "dark" : "light";
  if (document.documentElement.dataset.theme !== t) { document.documentElement.dataset.theme = t; mapColors = null; }
}
darkQuery.addEventListener("change", () => { applyTheme(S.settings.theme); render(); });

function render() {
  applyTheme(S.settings.theme);
  for (const th of document.querySelectorAll("#thead th")) {
    th.classList.toggle("sorted", th.dataset.col === S.sort.col);
    th.classList.toggle("up", th.dataset.col === S.sort.col && S.sort.dir > 0);
  }
  renderSidebar(); renderTable(); renderDetails(); renderStatus();
}

// Polling: the server answers {same:true} when nothing changed, so an idle window costs almost nothing.
// Fast while something runs, slower when idle or hidden; kick() refreshes right after an action.
let pollTimer = 0, polling = false, pollAgain = false;
function kick() { if (polling) { pollAgain = true; return; } clearTimeout(pollTimer); pollTimer = setTimeout(poll, 60); }
async function poll() {
  clearTimeout(pollTimer);
  polling = true;
  try {
    const st = await api("state?tag=" + encodeURIComponent(S.tag));
    if (!st.same) {
      S.tag = st.tag || "";
      S.items = st.items || []; S.settings = st.settings || {}; S.status = st.status || {}; S.cats = st.categories || [];
      for (const id of [...S.sel]) if (!byId(id)) S.sel.delete(id);
      render();
    }
    S.lost = false;
  } catch (e) {
    S.lost = true; statusKey = "";
    $("#statusbar").textContent = "Lost connection to ADM: " + e.message + ". Is ADM still running?";
  }
  polling = false;
  const busy = S.items.some((i) => isRunning(i.status) || i.status === "queued");
  const wait = pollAgain ? 60 : document.hidden ? 3000 : busy ? 600 : 1500;
  pollAgain = false;
  pollTimer = setTimeout(poll, wait);
}
document.addEventListener("visibilitychange", () => { if (!document.hidden) kick(); });

// ---------------------------------------------------------------- actions
async function act(action, ids, value) {
  return guarded(async () => {
    const r = await api("action", { action, ids, value });
    if (r.error) throw new Error(r.error);
    if (r.pending) newDownloadDialog(r.pending, false);
  });
}

function onToolbar(a) {
  const ids = [...S.sel];
  switch (a) {
    case "add": return addUrlDialog();
    case "share": return shareDialog();
    case "resume": return act("resume", ids);
    case "pause": return act("pause", ids);
    case "stopall": return guarded(() => api("queue", { action: "stop" }));
    case "delete": return confirmDelete(ids, false);
    case "delcompleted": {
      const n = S.items.filter((i) => i.status === "complete").length;
      if (!n) return toast("No completed downloads");
      return confirmDialog(`Remove ${n} completed download${n > 1 ? "s" : ""} from the list?`, "Files stay on your disk.", "Remove", () => act("delete-completed", []));
    }
    case "options": return optionsDialog();
    case "scheduler": return schedulerDialog();
    case "speed": return speedDialog();
    case "startqueue": return guarded(async () => { await api("queue", { action: "start" }); toast("Queue started"); });
    case "stopqueue": return guarded(async () => { await api("queue", { action: "stop" }); toast("Queue stopped"); });
    case "extension": return extensionDialog();
    case "hide-banner": localStorage.setItem("admHideBanner", "1"); return render();
  }
}

function confirmDelete(ids, withFile) {
  if (!ids.length) return;
  const n = ids.length;
  modal({
    title: withFile ? "Delete downloads and files?" : "Remove downloads?",
    body: h("p", {}, withFile ? `Remove ${n} download${n > 1 ? "s" : ""} from the list and delete ${n > 1 ? "their files" : "the file"} from disk? This cannot be undone.`
      : `Remove ${n} download${n > 1 ? "s" : ""} from the list? Unfinished parts are deleted; finished files stay on your disk.`),
    buttons: [["Cancel"], [withFile ? "Delete files" : "Remove", () => { act(withFile ? "delete-file" : "delete", ids); S.sel.clear(); }, "primary"]],
  });
}

function confirmDialog(title, text, ok, fn) {
  modal({ title, body: h("p", {}, text), buttons: [["Cancel"], [ok, fn, "primary"]] });
}

// ---------------------------------------------------------------- selection / keyboard / context menu
function wireList() {
  const tb = $("#tbody");
  tb.addEventListener("mousedown", (e) => {
    const tr = e.target.closest("tr"); if (!tr) return;
    const id = tr.dataset.id;
    const vis = visibleItems().map((i) => i.id);
    if (e.button === 2 && S.sel.has(id)) return;
    if (e.shiftKey && S.lastClick) {
      const a = vis.indexOf(S.lastClick), b = vis.indexOf(id);
      if (a >= 0 && b >= 0) { if (!e.ctrlKey) S.sel.clear(); vis.slice(Math.min(a, b), Math.max(a, b) + 1).forEach((x) => S.sel.add(x)); }
    } else if (e.ctrlKey || e.metaKey) { S.sel.has(id) ? S.sel.delete(id) : S.sel.add(id); S.lastClick = id; }
    else { S.sel = new Set([id]); S.lastClick = id; }
    render();
  });
  tb.addEventListener("dblclick", (e) => {
    const id = e.target.closest("tr")?.dataset.id; const it = id && byId(id); if (!it) return;
    if (it.status === "complete") act("open", [id]);
    else if (isActive(it.status) || it.status === "queued") act("pause", [id]);
    else act("resume", [id]);
  });
  $("#tableWrap").addEventListener("mousedown", (e) => { if (!e.target.closest("tr") && e.target.closest(".table-wrap") && !e.target.closest("thead")) { S.sel.clear(); render(); } });
  tb.addEventListener("contextmenu", (e) => { e.preventDefault(); const id = e.target.closest("tr")?.dataset.id; if (id) rowMenu(e.clientX, e.clientY); });
  document.addEventListener("contextmenu", (e) => { if (!e.target.closest("input,textarea")) e.preventDefault(); });
  document.addEventListener("mousedown", (e) => { if (!e.target.closest("#menu")) $("#menu").hidden = true; });
  document.addEventListener("keydown", (e) => {
    if ($(".overlay")) { if (e.key === "Escape") closeModal(); return; }
    if (e.target.closest("input,textarea,select")) return;
    if (e.key === "Delete") confirmDelete([...S.sel], e.shiftKey);
    else if (e.key === "a" && e.ctrlKey) { e.preventDefault(); visibleItems().forEach((i) => S.sel.add(i.id)); render(); }
    else if (e.key === "n" && e.ctrlKey) { e.preventDefault(); addUrlDialog(); }
    else if (e.key === "f" && e.ctrlKey) { e.preventDefault(); S.searchEl && S.searchEl.focus(); }
    else if (e.key === "Enter") { const s = selected(); if (s.length === 1 && s[0].status === "complete") act("open", [s[0].id]); }
  });
}

function rowMenu(x, y) {
  const sel = selected(); if (!sel.length) return;
  const it = sel[0], ids = sel.map((i) => i.id);
  const m = $("#menu");
  const I = (label, fn, dis) => h("div", { class: dis ? "dis" : "", onclick: () => { m.hidden = true; fn(); } }, label);
  m.replaceChildren(...[
    it.status === "complete" ? I("Open", () => act("open", [it.id])) : null,
    I("Open folder", () => act("folder", [it.id])),
    h("hr"),
    I("Resume", () => act("resume", ids), !sel.some((i) => i.status !== "complete" && !isActive(i.status))),
    I("Stop", () => act("pause", ids), !sel.some((i) => isRunning(i.status) || i.status === "queued")),
    I("Download again…", () => act("redownload", [it.id]), isTorrent(it)),
    it.magnet ? I("Copy magnet link", () => copyText(it.magnet, "Magnet link copied")) : null,
    isTorrent(it) && it.status === "complete" ? I("Share again (seed)", () => act("seed", [it.id])) : null,
    it.status === "seeding" ? I("Stop sharing", () => act("pause", [it.id])) : null,
    !isTorrent(it) && it.status === "complete" ? I("Share with others (P2P)…", () => shareDialog(it.path)) : null,
    h("hr"),
    isTorrent(it) ? null : I("Copy address", () => copyText(it.url, "Address copied")),
    I("Speed limit…", () => itemSpeedDialog(it)),
    I("Properties", () => properties(it.id)),
    h("hr"),
    I("Remove from list", () => confirmDelete(ids, false)),
    I("Delete with file", () => confirmDelete(ids, true)),
  ].filter(Boolean));
  m.hidden = false;
  const r = m.getBoundingClientRect();
  m.style.left = Math.min(x, innerWidth - r.width - 8) + "px";
  m.style.top = Math.min(y, innerHeight - r.height - 8) + "px";
}

// ---------------------------------------------------------------- modal plumbing
let standaloneMode = false;
function modal({ title, body, buttons = [], wide, onClose }) {
  if (!standaloneMode) $("#modalRoot").replaceChildren();
  const close = () => { closeModal(); onClose && onClose(); };
  const foot = h("footer", {});
  for (const [label, fn, cls] of buttons) {
    const b = h("button", { class: "btn " + (cls || ""), onclick: async () => { if (fn) { const keep = await fn(b); if (keep === true) return; } close(); } }, label);
    if (cls && cls.includes("left")) b.classList.add("left");
    foot.append(b);
  }
  const m = h("div", { class: "modal" + (wide ? " wide" : "") }, h("header", {}, h("img", { src: "icon.png", alt: "" }), title), h("div", { class: "mbody" }, body), foot);
  if (standaloneMode) {
    $("#standalone").replaceChildren(m);
    document.title = "Art Download Manager - " + title;
  } else {
    const ov = h("div", { class: "overlay", onmousedown: (e) => { if (e.target === ov) close(); } }, m);
    $("#modalRoot").replaceChildren(ov);
  }
  setTimeout(() => m.querySelector("input:not([readonly]),select,textarea")?.focus(), 30);
  return m;
}
function closeModal() {
  if (standaloneMode) { finishStandalone(); return; }
  $("#modalRoot").replaceChildren();
}
function finishStandalone() {
  window.close();
  setTimeout(() => $("#standalone").replaceChildren(h("div", { class: "empty" }, h("div", { class: "empty-icon" }), h("h3", {}, "Done"), h("p", {}, "You can close this window."))), 200);
}
const field = (label, input, note) => h("label", { class: "field" }, h("span", {}, label), input, note || null);

// ---------------------------------------------------------------- dialogs
function addUrlDialog(prefill = "") {
  const url = h("input", { type: "text", placeholder: "https://…  or  magnet:?xt=…", value: prefill });
  const fileIn = h("input", { type: "file", accept: ".torrent,application/x-bittorrent", hidden: true });
  fileIn.onchange = async () => {
    const f = fileIn.files[0]; if (!f) return;
    const buf = new Uint8Array(await f.arrayBuffer());
    let bin = ""; for (let i = 0; i < buf.length; i += 0x8000) bin += String.fromCharCode.apply(null, buf.subarray(i, i + 0x8000));
    try { const r = await api("add-torrent", { data: btoa(bin) }); newDownloadDialog(r.id, false); } catch (e) { toast(e.message, true); }
  };
  const ref = h("input", { type: "text", placeholder: "optional" });
  const useAuth = h("input", { type: "checkbox" });
  const user = h("input", { type: "text" }), pass = h("input", { type: "password" });
  const auth = h("div", { class: "grid2", hidden: true }, field("Login", user), field("Password", pass));
  useAuth.onchange = () => (auth.hidden = !useAuth.checked);
  const go = async () => {
    try {
      const r = await api("add-url", { url: url.value.trim(), referrer: ref.value.trim(), user: useAuth.checked ? user.value : "", password: useAuth.checked ? pass.value : "" });
      newDownloadDialog(r.id, false);
    } catch (e) { toast(e.message, true); return true; }
    return true; // the next dialog replaced this one
  };
  url.addEventListener("keydown", (e) => { if (e.key === "Enter") go(); });
  modal({
    title: "Add URL",
    body: h("div", {}, field("Address or magnet link", url), field("Referrer page", ref), h("label", { class: "chk" }, useAuth, "Use authorization"), auth,
      h("p", {}, h("button", { class: "btn sm", onclick: () => fileIn.click() }, "Open a .torrent file…"), fileIn),
      h("p", { class: "note" }, "Tip: to add many links at once, use ", h("a", { href: "#", onclick: (e) => { e.preventDefault(); batchTextDialog(); } }, "Add a list of URLs"), ".")),
    buttons: [["Cancel"], ["Next", go, "primary"]],
  });
}

function batchTextDialog() {
  const ta = h("textarea", { rows: 12, placeholder: "One address per line" });
  modal({
    title: "Add a list of URLs", wide: true, body: ta,
    buttons: [["Cancel"], ["Next", async () => {
      const urls = ta.value.split(/\s+/).filter(Boolean);
      const r = await guarded(() => api("add-urls", { urls }));
      if (r && r.count) batchDialog(r.batch); else if (r) toast("No valid http(s) addresses found", true);
      return true;
    }, "primary"]],
  });
}

async function newDownloadDialog(id, standalone) {
  let info;
  try { info = await api("item/" + id); } catch (e) { return standalone ? showGone(e.message) : toast(e.message, true); }
  const it = info.item;
  const isStream = it.kind === "hls" || it.kind === "dash";
  const isTor = it.kind === "torrent";
  const fileList = h("div", { class: "pick-list", style: "max-height:120px;padding:6px 10px;font-size:12px", hidden: true });
  const cat = h("select", {}, ...info.categories.map((c) => h("option", { value: c, selected: c === it.category }, c)));
  const folder = h("input", { type: "text", value: it.save_dir });
  const name = h("input", { type: "text", value: it.filename, readonly: isTor, title: isTor ? "Torrents keep the names chosen by whoever shared them" : "" });
  const desc = h("input", { type: "text", value: it.description || "" });
  const quality = h("select", {}, h("option", {}, "Checking available qualities…"));
  const status = h("div", { class: "note probe" }, "Checking the link…");
  let userEditedName = false, variants = [];
  name.addEventListener("input", () => (userEditedName = true));
  cat.onchange = () => { folder.value = info.folders[cat.value] || folder.value; };
  const browse = h("button", { class: "btn", onclick: async () => { const r = await guarded(() => api("pick-folder", { initial: folder.value })); if (r && r.path) folder.value = r.path; } }, "Browse…");
  const startBtnHolder = {};
  const body = h("div", {},
    field("Address", h("input", { type: "text", value: it.url, readonly: true, title: it.url })),
    h("div", { class: "grid2" }, field("Category", cat), isStream ? field("Quality", quality) : h("div")),
    field("Save to folder", h("div", { class: "row" }, h("div", { class: "grow" }, folder), browse)),
    field(isTor ? "Name" : "File name", name),
    isTor ? fileList : field("Description", desc),
    status,
  );
  const submit = (start) => async () => {
    try {
      await api("confirm", { id, filename: name.value, folder: folder.value, category: cat.value, description: desc.value,
        variant: isStream && variants.length ? variants[quality.selectedIndex]?.id ?? "" : null, start });
      if (!standalone) toast(start ? "Download started" : "Added to the list");
    } catch (e) { toast(e.message, true); return true; }
  };
  const m = modal({
    title: isTor ? "Download torrent (P2P)" : isStream ? "Download video" : "Download file info", body,
    buttons: [["Cancel", () => api("discard", { id }).catch(() => {})], ["Download later", submit(false)], ["Start download", submit(true), "primary"]],
  });
  startBtnHolder.btn = m.querySelector("footer .btn.primary");

  try {
    const r = await api("probe", { id });
    if (r.error) { status.className = "note probe err"; status.textContent = "Could not check the link: " + r.error + " (you can still try)."; return; }
    if (r.torrent) {
      const t = r.torrent;
      name.value = r.filename || name.value;
      guessCategory(ext(t.name || "").toLowerCase(), cat, folder, info);
      if (t.magnet) status.textContent = "Magnet link: the file list arrives from other peers once the download starts.";
      else {
        status.textContent = `${t.num_files} file${t.num_files === 1 ? "" : "s"} · ${fmtSize(t.size)}${t.private ? " · private torrent (tracker only)" : ""}`;
        fileList.hidden = false;
        fileList.replaceChildren(...t.files.map((f) => h("div", { class: "nm" }, f)), t.num_files > t.files.length ? h("div", { class: "note" }, `…and ${t.num_files - t.files.length} more`) : null);
      }
      if (!r.p2p_enabled) { status.className = "note probe err"; status.textContent = "Peer-to-peer is turned off in Options → P2P."; startBtnHolder.btn.disabled = true; }
    } else if (r.http) {
      const p = r.http;
      if (!userEditedName && p.filename && p.filename !== "download") {
        name.value = p.filename;
        guessCategory(ext(p.filename).toLowerCase(), cat, folder, info);
      }
      status.textContent = `${p.size >= 0 ? fmtSize(p.size) : "Unknown size"}${p.content_type ? "  ·  " + p.content_type : ""}  ·  ${p.ranges ? "Resume supported, multi-connection" : "No resume support (single connection)"}`;
    } else if (r.stream) {
      const s = r.stream;
      if (s.drm) {
        status.className = "note probe err";
        status.textContent = `This video is DRM-protected (${s.drm}) and cannot be downloaded.`;
        startBtnHolder.btn.disabled = true;
        quality.replaceChildren(h("option", {}, "Protected"));
        return;
      }
      variants = s.variants || [];
      quality.replaceChildren(...variants.map((v) => h("option", {}, v.label)));
      let idx = 0;
      const pref = info.preferred_quality;
      if (pref === "worst") idx = variants.length - 1;
      else if (pref && pref !== "best") { const t = +pref; const k = variants.findIndex((v) => v.height && v.height <= t); if (k >= 0) idx = k; }
      if (it.variant) { const k = variants.findIndex((v) => v.id === it.variant); if (k >= 0) idx = k; }
      quality.selectedIndex = idx;
      status.textContent = `${s.kind.toUpperCase()} stream${s.duration ? "  ·  " + fmtEta(s.duration) : ""}${s.live ? "  ·  LIVE: records until you press Stop" : ""}${info.ffmpeg ? "" : "  ·  ffmpeg not found, so audio and video may be saved separately"}`;
    }
  } catch (e) { status.className = "note probe err"; status.textContent = e.message; }
}

function guessCategory(e, cat, folder, info) {
  const map = { Compressed: "zip rar 7z gz gzip tar bz2 xz z lzh arj cab iso img zst", Documents: "pdf doc docx xls xlsx ppt pptx pps txt rtf odt ods odp epub csv",
    Music: "mp3 m4a aac wav wma ogg oga flac opus aif aiff ra mpa", Programs: "exe msi msu msix appx apk dmg pkg deb rpm bin jar",
    Video: "mp4 m4v mkv avi mov wmv flv webm mpg mpeg mpe 3gp ogv ts rm rmvb asf qt" };
  let c = "General";
  for (const [k, v] of Object.entries(map)) if (v.split(" ").includes(e)) c = k;
  if (cat.value !== c) { cat.value = c; folder.value = info.folders[c] || folder.value; }
}

function showGone(msg) {
  $("#standalone").replaceChildren(h("div", { class: "empty" }, h("div", { class: "empty-icon" }), h("h3", {}, "Nothing to do"), h("p", {}, msg)));
}

async function batchDialog(bid, standalone) {
  let data;
  try { data = await api("batch/" + bid); } catch (e) { return standalone ? showGone(e.message) : toast(e.message, true); }
  const items = data.items;
  const checked = new Set(items.filter((i) => i.category !== "General").map((i) => i.id));
  const filter = h("input", { type: "text", placeholder: "Filter by type, e.g. zip pdf mp4" });
  const list = h("div", { class: "pick-list" });
  const count = h("span", { class: "note" });
  const visible = () => {
    const f = filter.value.toLowerCase().split(/[\s,]+/).map((x) => x.replace(/^\./, "")).filter(Boolean);
    return f.length ? items.filter((i) => f.includes(ext(i.filename).toLowerCase())) : items;
  };
  const draw = () => {
    list.replaceChildren(...visible().map((i) => {
      const cb = h("input", { type: "checkbox", checked: checked.has(i.id), onchange: () => { cb.checked ? checked.add(i.id) : checked.delete(i.id); upd(); } });
      return h("label", {}, cb, h("div", { style: "min-width:0" }, h("div", { class: "nm" }, i.filename), h("div", { class: "u" }, i.url)), h("span", { class: "note" }, i.category));
    }));
    upd();
  };
  const upd = () => { const vis = new Set(visible().map((i) => i.id)); count.textContent = `${[...checked].filter((x) => vis.has(x)).length} of ${vis.size} selected`; };
  filter.addEventListener("input", draw);
  const all = (on) => { for (const i of visible()) on ? checked.add(i.id) : checked.delete(i.id); draw(); };
  const go = (start) => async () => {
    const vis = new Set(visible().map((i) => i.id));
    const ids = [...checked].filter((x) => vis.has(x));
    if (!ids.length) { toast("Nothing selected", true); return true; }
    const r = await guarded(() => api("batch-confirm", { bid, ids, start }));
    if (r && !standalone) toast(`Added ${r.count} downloads`);
  };
  modal({
    title: `Download links (${items.length})`, wide: true,
    body: h("div", {}, h("div", { class: "row", style: "margin-bottom:8px" }, h("div", { class: "grow" }, filter),
      h("button", { class: "btn sm", onclick: () => all(true) }, "Select all"), h("button", { class: "btn sm", onclick: () => all(false) }, "Select none")), list, count),
    buttons: [["Cancel"], ["Add paused", go(false)], ["Download", go(true), "primary"]],
  });
  draw();
}

function shareDialog(prefill = "") {
  const path = h("input", { type: "text", placeholder: "C:\\Users\\you\\Videos\\my-video.mp4", value: prefill });
  const pickF = h("button", { class: "btn", onclick: async () => { const r = await guarded(() => api("pick-file", { title: "Choose a file to share" })); if (r && r.path) path.value = r.path; } }, "File…");
  const pickD = h("button", { class: "btn", onclick: async () => { const r = await guarded(() => api("pick-folder", {})); if (r && r.path) path.value = r.path; } }, "Folder…");
  const ok = h("input", { type: "checkbox" });
  modal({
    title: "Share with others (peer-to-peer)",
    body: h("div", {},
      h("p", {}, "ADM makes a magnet link for a file or folder and shares it straight from your computer. Anyone with the link can download it from you (and from each other) while ADM is running."),
      field("File or folder to share", h("div", { class: "row" }, h("div", { class: "grow" }, path), pickF, pickD)),
      h("label", { class: "chk" }, ok, "I own this content or have the right to share it."),
      h("p", { class: "note" }, "Your IP address is visible to people who download from you. Stop sharing at any time; ADM never deletes the original.")),
    buttons: [["Cancel"], ["Start sharing", async () => {
      if (!ok.checked) { toast("Please confirm you have the right to share it", true); return true; }
      try { const r = await api("share", { path: path.value.trim() }); shareLinkDialog(r.id); } catch (e) { toast(e.message, true); }
      return true;
    }, "primary"]],
  });
}

function shareLinkDialog(id) {
  const box = h("input", { type: "text", readonly: true, value: "Preparing…" });
  const note = h("p", { class: "note" }, "ADM is checking the file. Big files take a moment.");
  const copy = h("button", { class: "btn primary", disabled: true, onclick: () => copyText(box.value, "Magnet link copied") }, "Copy");
  modal({ title: "Your share link", body: h("div", {}, field("Magnet link", h("div", { class: "row" }, h("div", { class: "grow" }, box), copy)), note), buttons: [["Close", null, "primary"]] });
  const tick = () => {
    const it = byId(id);
    if (!document.body.contains(box)) return;
    if (it && it.magnet) {
      box.value = it.magnet; copy.disabled = false;
      note.textContent = "Send this link to the people you want to share with. They can open it in ADM, qBittorrent, Transmission or any BitTorrent app.";
      return;
    }
    if (it && it.status === "error") { note.className = "note err"; note.textContent = it.error; return; }
    if (it && it.info) note.textContent = it.info;
    setTimeout(tick, 500);
  };
  tick();
}

function properties(id) {
  const it = byId(id); if (!it) return;
  const rows = [["File", it.filename], ["Saved to", it.save_dir], ["Address", it.url], ["Final address", it.final_url], ["Referrer", it.referrer || it.page_url],
    ["Type", it.kind.toUpperCase() + (it.variant ? "  ·  quality " + it.variant : "")], ["Size", fmtSize(it.size)], ["Status", statusText(it)], ["Error", it.error], ["Added", fmtDate(it.created)], ["Finished", fmtDate(it.finished)]];
  modal({ title: "Properties", wide: true, body: h("div", {}, ...rows.filter((r) => r[1]).map(([k, v]) => field(k, h("input", { type: "text", value: v, readonly: true })))), buttons: [["Close", null, "primary"]] });
}

function speedDialog() {
  const v = h("input", { type: "number", min: 0, step: 50, value: S.settings.speed_limit_kbps || 0 });
  modal({ title: "Speed limiter", body: field("Maximum total download speed (KB/s, 0 = unlimited)", v),
    buttons: [["Cancel"], ["Turn off", () => guarded(() => api("speed", { kbps: 0 }))], ["Apply", () => guarded(() => api("speed", { kbps: String(Math.max(0, +v.value || 0)) })), "primary"]] });
}

function itemSpeedDialog(it) {
  const v = h("input", { type: "number", min: 0, step: 50, value: it.speed_limit_kbps || 0 });
  modal({ title: "Speed limit for this download", body: field("KB/s (0 = unlimited)", v),
    buttons: [["Cancel"], ["Apply", () => act("speed", [it.id], String(Math.max(0, +v.value || 0))), "primary"]] });
}

function schedulerDialog() {
  const sc = S.settings.schedule || {};
  const en = h("input", { type: "checkbox", checked: !!sc.enabled });
  const start = h("input", { type: "time", value: sc.start || "02:00" });
  const stop = h("input", { type: "time", value: sc.stop || "" });
  const conc = h("input", { type: "number", min: 1, max: 20, value: S.settings.max_concurrent || 3 });
  const fin = h("select", {}, ...[["nothing", "Do nothing"], ["sleep", "Put the computer to sleep"], ["shutdown", "Shut down the computer"]]
    .map(([v, t]) => h("option", { value: v, selected: (sc.on_finish || "nothing") === v }, t)));
  modal({
    title: "Scheduler",
    body: h("div", {}, h("label", { class: "chk" }, en, "Start the download queue at a set time every day"),
      h("div", { class: "grid2" }, field("Start at", start), field("Stop at (optional)", stop)),
      h("div", { class: "grid2" }, field("Downloads at the same time", conc), field("When the queue finishes", fin)),
      h("p", { class: "note" }, "Add downloads with \"Download later\", then let the scheduler run them. Shut down gives you 60 seconds to cancel.")),
    buttons: [["Start queue now", () => guarded(() => api("queue", { action: "start" })), "left"], ["Cancel"],
      ["Save", () => guarded(() => api("settings", { schedule: { enabled: en.checked, start: start.value, stop: stop.value, on_finish: fin.value }, max_concurrent: +conc.value || 3 })), "primary"]],
  });
}

function optionsDialog(tab = "General") {
  const s = JSON.parse(JSON.stringify(S.settings));
  const tabs = ["General", "Connection", "Save to", "File types", "Video", "P2P", "Browser"];
  const pane = h("div", {});
  const bar = h("div", { class: "tabs" }, ...tabs.map((t) => h("button", { "data-t": t, onclick: () => show(t) }, t)));
  const chk = (k, label) => { const c = h("input", { type: "checkbox", checked: !!s[k], onchange: () => (s[k] = c.checked) }); return h("label", { class: "chk" }, c, label); };
  const num = (k, label, min, max) => { const i = h("input", { type: "number", min, max, value: s[k], oninput: () => (s[k] = +i.value) }); return field(label, i); };
  const txt = (k, label, ph) => { const i = h("input", { type: "text", value: s[k] || "", placeholder: ph || "", oninput: () => (s[k] = i.value) }); return field(label, i); };
  const panes = {
    General: () => [chk("show_start_dialog", "Ask for the file name and folder before each download"), chk("show_complete_dialog", "Show a notification when a download finishes"),
      field("Theme", (() => { const sel = h("select", { onchange: () => { s.theme = sel.value; applyTheme(sel.value); render(); } }, ...[["system", "Match Windows"], ["light", "Light"], ["dark", "Dark"]].map(([v, t]) => h("option", { value: v, selected: (s.theme || "system") === v }, t))); return sel; })()),
      h("p", { class: "note" }, "Closing this window keeps ADM running in the notification area (bottom-right of the taskbar), so your browser can keep handing it downloads. Use Exit there to quit.")],
    Connection: () => [h("div", { class: "grid2" }, num("connections", "Connections per download", 1, 32), num("max_concurrent", "Downloads at the same time", 1, 20),
      num("speed_limit_kbps", "Total speed limit (KB/s, 0 = off)", 0), num("retries", "Retries per connection", 0, 100), num("timeout", "Timeout (seconds)", 5, 600)),
      txt("proxy", "HTTP(S) proxy", "e.g. http://127.0.0.1:8080")],
    "Save to": () => {
      const i = h("input", { type: "text", value: s.download_dir, oninput: () => (s.download_dir = i.value) });
      return [field("Download folder", h("div", { class: "row" }, h("div", { class: "grow" }, i), h("button", { class: "btn", onclick: async () => { const r = await guarded(() => api("pick-folder", { initial: i.value })); if (r && r.path) { i.value = r.path; s.download_dir = r.path; } } }, "Browse…"))),
        chk("use_category_folders", "Put files in a sub-folder per category (Video, Music, Documents…)")];
    },
    "File types": () => {
      const ta = h("textarea", { rows: 6, oninput: () => (s.capture_exts = ta.value.split(/[\s,]+/).filter(Boolean)) }, (s.capture_exts || []).join(" ").toUpperCase());
      return [field("The browser hands these file types to ADM", ta), num("capture_min_kb", "Don't take over files smaller than (KB)", 0),
        h("p", { class: "note" }, "The browser extension picks up changes automatically.")];
    },
    Video: () => [txt("ffmpeg_path", "ffmpeg.exe location (optional)", "leave empty to look next to ADM.exe and on PATH"),
      h("p", { class: "note " + (S.status.ffmpeg ? "ok" : "err") }, S.status.ffmpeg ? "Using " + S.status.ffmpeg : "ffmpeg not found. Videos still download; to get single .mp4 files, put ffmpeg.exe next to ADM.exe (free from ffmpeg.org)."),
      h("div", { class: "grid2" }, field("Preferred quality", (() => { const sel = h("select", { onchange: () => (s.preferred_quality = sel.value) }, ...["best", "2160", "1440", "1080", "720", "480", "360", "worst"].map((q) => h("option", { value: q, selected: s.preferred_quality === q }, q === "best" || q === "worst" ? q[0].toUpperCase() + q.slice(1) : q + "p"))); return sel; })()),
        num("stream_connections", "Parallel segment downloads", 1, 32)),
      h("p", { class: "note" }, "DRM-protected video (Netflix, Prime Video, Disney+, Spotify…) is detected and not downloaded.")],
    P2P: () => {
      const tr = h("textarea", { rows: 3, oninput: () => (s.share_trackers = tr.value.split(/\s+/).filter(Boolean)) }, (s.share_trackers || []).join("\n"));
      const ratio = h("input", { type: "number", min: 0, step: 0.1, value: s.seed_ratio, oninput: () => (s.seed_ratio = +ratio.value) });
      return [chk("p2p_enabled", "Enable peer-to-peer (BitTorrent): magnet links, .torrent files and sharing"),
        h("div", { class: "grid2" }, num("p2p_port", "Listening port (TCP + UDP)", 1024, 65535), num("p2p_max_peers", "Peers per torrent", 5, 500),
          num("p2p_download_kbps", "P2P download limit (KB/s, 0 = off)", 0), num("p2p_upload_kbps", "P2P upload limit (KB/s, 0 = off)", 0)),
        chk("p2p_dht", "Use the DHT to find peers without a tracker"),
        chk("seed_after_download", "Keep sharing torrents after they finish downloading"),
        field("Stop sharing a download at ratio (uploaded ÷ size, 0 = never)", ratio),
        field("Trackers added to files you share (one per line)", tr),
        h("p", { class: "note" }, "Windows may ask whether ADM may use the network the first time P2P starts: allow it on private networks. Only download and share content you have the right to.")];
    },
    Browser: () => {
      const list = h("div", { class: "pick-list" });
      const draw = () => list.replaceChildren(...(s.approved_origins.length ? s.approved_origins.map((o) => h("label", { style: "grid-template-columns:1fr auto" }, h("span", { class: "nm" }, o),
        h("button", { class: "btn sm danger", onclick: (e) => { e.preventDefault(); s.approved_origins = s.approved_origins.filter((x) => x !== o); draw(); } }, "Remove"))) : [h("div", { class: "note", style: "padding:10px" }, "No browser connected yet.")]));
      draw();
      return [field("Extensions allowed to send downloads", list), h("p", {}, h("button", { class: "btn", onclick: () => extensionDialog() }, "Install the browser extension…")),
        num("bridge_port", "Connection port (restart ADM after changing; set the same port in the extension)", 1024, 65535)];
    },
  };
  function show(t) {
    for (const b of bar.children) b.classList.toggle("on", b.dataset.t === t);
    pane.replaceChildren(...panes[t]());
  }
  const restoreTheme = () => { applyTheme(S.settings.theme); render(); };
  modal({ title: "Options", wide: true, body: h("div", {}, bar, pane), onClose: restoreTheme,
    buttons: [["Cancel"], ["Save", async () => { try { const r = await api("settings", s); if (r.settings) S.settings = r.settings; toast("Settings saved"); } catch (e) { toast(e.message, true); return true; } }, "primary"]] });
  show(tab);
}

function extensionDialog() {
  const out = h("p", { class: "note" });
  modal({
    title: "Connect your browser", wide: true,
    body: h("div", {},
      h("p", {}, "The Art Download Manager extension hands your browser downloads and the videos you watch to ADM. It works in Microsoft Edge, Google Chrome, Brave and Opera."),
      h("ol", { class: "steps" },
        h("li", {}, "Click ", h("b", {}, "Save extension folder"), " below. ADM saves the extension and opens the folder."),
        h("li", {}, "In your browser, open ", h("code", {}, "edge://extensions"), " or ", h("code", {}, "chrome://extensions"), " and turn on ", h("b", {}, "Developer mode"), "."),
        h("li", {}, "Click ", h("b", {}, "Load unpacked"), " and choose the folder ADM opened."),
        h("li", {}, "ADM asks once whether to allow the extension. Click ", h("b", {}, "Yes"), ".")),
      out),
    buttons: [["Close"], ["Save extension folder", async () => { const r = await guarded(() => api("install-extension", {})); if (r) { out.textContent = "Saved to " + r.path; out.className = "note ok"; } return true; }, "primary"]],
  });
}

// ---------------------------------------------------------------- start
async function start() {
  if (!TOKEN) { document.body.textContent = "Open Art Download Manager from its icon. This page needs to be opened by the app."; return; }
  const [route, arg] = location.hash.replace(/^#/, "").split("/");
  try {
    const st = await api("state");
    applyTheme(st.settings.theme);
  } catch (e) { /* shown below */ }
  if (route === "new" || route === "batch") {
    standaloneMode = true;
    $("#standalone").hidden = false;
    document.title = "Art Download Manager - New download";
    return route === "new" ? newDownloadDialog(arg, true) : batchDialog(arg, true);
  }
  $("#main").hidden = false;
  buildToolbar();
  $("#toolbar").addEventListener("click", (e) => { const a = e.target.closest("[data-act]")?.dataset.act; if (a) onToolbar(a); });
  $("#banner").addEventListener("click", (e) => { const a = e.target.closest("[data-act]")?.dataset.act; if (a) onToolbar(a); });
  wireList();
  await poll();
  if (route === "add") addUrlDialog();
  if (route === "extension") extensionDialog();
  history.replaceState(null, "", location.pathname);
}
start();
