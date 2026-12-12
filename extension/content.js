/* Art Download Manager (ADM) extension: content script.
 *  - draws the "Download this video" panel over video players (inside a closed shadow root,
 *    so page CSS can't break it and the page can't read it)
 *  - collects links for "Download all links"
 * It reads its settings straight from extension storage, so loading a page (or an ad frame)
 * no longer wakes the service worker or pings the ADM app.
 */
(() => {
  if (window.__admContent) return;
  window.__admContent = true;

  const HOST = location.hostname;
  let enabled = false;
  let current = null;        // video the panel is attached to
  let hideTimer = 0;
  let menuOpen = false;

  // ---------- panel UI -------------------------------------------------------------------------
  const holder = document.createElement("adm-panel");
  holder.style.cssText = "all:initial;position:fixed;z-index:2147483647;top:0;left:0;display:none;";
  const root = holder.attachShadow({ mode: "closed" });
  root.innerHTML = `
    <style>
      :host { all: initial; }
      * { box-sizing: border-box; font: 13px/1.3 "Segoe UI", system-ui, -apple-system, sans-serif; }
      .btn { display:flex; align-items:center; gap:6px; cursor:pointer; user-select:none;
             background:#2b59c3; color:#fff; border-radius:8px; padding:6px 10px 6px 8px;
             box-shadow:0 2px 10px rgba(0,0,0,.35); border:1px solid rgba(255,255,255,.25); white-space:nowrap; }
      .btn:hover { background:#3a6ad6; }
      .btn svg { width:16px; height:16px; flex:none; }
      .x { margin-left:4px; opacity:.75; padding:0 2px; border-radius:4px; }
      .x:hover { opacity:1; background:rgba(255,255,255,.2); }
      .menu { position:absolute; top:36px; right:0; min-width:260px; max-width:420px; background:#fff; color:#1f2328;
              border-radius:8px; box-shadow:0 8px 28px rgba(0,0,0,.35); padding:6px; display:none; }
      .menu.open { display:block; }
      .item { padding:8px 10px; border-radius:6px; cursor:pointer; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
      .item:hover { background:#e8f0ff; }
      .item.off { color:#8a8f98; cursor:default; }
      .item.off:hover { background:none; }
      .note { padding:8px 10px; color:#5f6670; white-space:normal; }
      .err { padding:8px 10px; color:#c92a2a; white-space:normal; }
      .sep { height:1px; background:#e6e8eb; margin:4px 0; }
      .small { font-size:12px; color:#5f6670; }
    </style>
    <div class="btn" part="btn" title="Download with ADM">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round">
        <path d="M12 4v11"/><path d="M7 10l5 5 5-5"/><path d="M5 20h14"/></svg>
      <span>Download this video</span><span class="x" title="Hide">✕</span>
    </div>
    <div class="menu"></div>`;
  const btn = root.querySelector(".btn");
  const menu = root.querySelector(".menu");
  const closeX = root.querySelector(".x");

  function mount() {
    if (!holder.isConnected) (document.documentElement || document.body).appendChild(holder);
  }

  function place() {
    if (!current || !current.isConnected) return hide(true);
    const r = current.getBoundingClientRect();
    if (r.width < 160 || r.height < 90 || r.bottom < 0 || r.top > innerHeight) return hide(true);
    const w = btn.offsetWidth || 190;
    holder.style.left = Math.max(4, Math.min(innerWidth - w - 8, r.right - w - 10)) + "px";
    holder.style.top = Math.max(4, r.top + 10) + "px";
  }

  function show(video) {
    if (!enabled) return;
    current = video;
    mount();
    holder.style.display = "block";
    place();
    clearTimeout(hideTimer);
    hideTimer = setTimeout(() => hide(false), 5000);
  }

  function hide(force) {
    if (menuOpen && !force) return;
    holder.style.display = "none";
    menu.classList.remove("open");
    menuOpen = false;
  }

  holder.addEventListener("mouseenter", () => clearTimeout(hideTimer));
  holder.addEventListener("mouseleave", () => { hideTimer = setTimeout(() => hide(false), 2500); });

  closeX.addEventListener("click", (e) => {
    e.stopPropagation();
    menu.innerHTML = "";
    const it = el("div", "item", "Hide for now");
    it.onclick = () => hide(true);
    const it2 = el("div", "item", `Never show on ${HOST}`);
    it2.onclick = () => { chrome.runtime.sendMessage({ type: "hidePanelOnSite", host: HOST }); enabled = false; hide(true); };
    menu.append(it, it2);
    openMenu();
  });

  btn.addEventListener("click", async (e) => {
    if (e.target === closeX) return;
    if (menuOpen) { menu.classList.remove("open"); menuOpen = false; return; }
    menu.innerHTML = "";
    menu.append(el("div", "note", "Looking for video streams…"));
    openMenu();
    const v = current;
    const src = v && v.currentSrc && !v.currentSrc.startsWith("blob:") ? v.currentSrc : "";
    const drm = !!(v && v.mediaKeys);
    let res;
    try {
      res = await chrome.runtime.sendMessage({ type: "getMedia", src, drm });
    } catch (err) {
      return renderError("The extension was updated. Reload this page.");
    }
    if (!res || res.error) return renderError(res ? res.error : "No answer from the extension");
    menu.innerHTML = "";
    if (!res.client.online) {
      menu.append(el("div", "err", "ADM is not running. Start the ADM app, then click again."));
    }
    const entries = res.entries || [];
    if (!entries.length) {
      menu.append(el("div", "note", "No video stream detected yet. Play the video for a few seconds, then try again."));
    }
    for (const entry of entries) {
      const it = el("div", entry.drm ? "item off" : "item", entry.label);
      it.title = entry.media ? entry.media.url : "";
      if (!entry.drm && entry.media) {
        it.onclick = async () => {
          it.textContent = "Sending to ADM…";
          const r = await chrome.runtime.sendMessage({ type: "download", entry }).catch(err => ({ error: String(err) }));
          if (r && r.error) { it.textContent = entry.label; renderError(r.error, true); }
          else { menu.classList.remove("open"); menuOpen = false; hide(true); }
        };
      }
      menu.append(it);
    }
    menu.append(el("div", "sep"), el("div", "note small", "Quality and file name are confirmed in ADM."));
  });

  function openMenu() { menu.classList.add("open"); menuOpen = true; clearTimeout(hideTimer); }

  function renderError(msg, append) {
    if (!append) menu.innerHTML = "";
    menu.append(el("div", "err", msg));
    openMenu();
  }

  function el(tag, cls, text) {
    const n = document.createElement(tag);
    n.className = cls;
    if (text) n.textContent = text;
    return n;
  }

  // ---------- watch videos -------------------------------------------------------------------
  function hook(v) {
    if (v.__adm) return;
    v.__adm = true;
    v.addEventListener("mouseenter", () => show(v));
    v.addEventListener("mousemove", () => { if (holder.style.display === "none" || current !== v) show(v); });
    v.addEventListener("play", () => show(v));
  }

  const videos = document.getElementsByTagName("video"); // live list: no re-query needed
  function scan() {
    if (!enabled) return;
    for (let i = 0; i < videos.length; i++) hook(videos[i]);
  }
  // DOM changes come in bursts on busy pages: look for new players at most every 400 ms, when idle
  let scanQueued = false;
  function queueScan() {
    if (scanQueued) return;
    scanQueued = true;
    const run = () => { scanQueued = false; scan(); };
    setTimeout(() => (window.requestIdleCallback ? requestIdleCallback(run, { timeout: 800 }) : run()), 400);
  }
  let observer = null;
  function watch(on) {
    if (on && !observer) {
      scan();
      observer = new MutationObserver((muts) => {
        for (const m of muts) if (m.addedNodes.length) { queueScan(); return; }
      });
      observer.observe(document.documentElement, { childList: true, subtree: true });
    } else if (!on && observer) {
      observer.disconnect(); observer = null; hide(true);
    }
  }

  // Some players put a transparent layer over the <video>; catch hovers on it too.
  let lastMove = 0;
  document.addEventListener("mousemove", (e) => {
    if (!enabled || !videos.length || holder.style.display === "block") return;
    const now = Date.now();
    if (now - lastMove < 150) return;
    lastMove = now;
    for (const v of videos) {
      const r = v.getBoundingClientRect();
      if (r.width >= 160 && e.clientX >= r.left && e.clientX <= r.right && e.clientY >= r.top && e.clientY <= r.bottom) {
        show(v);
        break;
      }
    }
  }, { passive: true });

  addEventListener("scroll", () => { if (holder.style.display === "block") place(); }, { passive: true, capture: true });
  addEventListener("resize", () => { if (holder.style.display === "block") place(); }, { passive: true });
  document.addEventListener("fullscreenchange", () => {
    // in fullscreen only the fullscreen element is painted: move the panel inside it
    const fs = document.fullscreenElement;
    if (fs && fs !== holder.parentNode && fs.appendChild) { try { fs.appendChild(holder); } catch (e) { /* */ } }
    else if (!fs) mount();
    if (holder.style.display === "block") place();
  });

  // magnet: links go to ADM's peer-to-peer downloader (when ADM is running and connected)
  let magnetsOn = false;
  document.addEventListener("click", (e) => {
    const a = e.target.closest && e.target.closest('a[href^="magnet:"]');
    if (!a || !magnetsOn || e.defaultPrevented) return;
    e.preventDefault();
    const href = a.href;
    chrome.runtime.sendMessage({ type: "magnet", url: href }).then((r) => {
      if (r && r.error) location.href = href; // let the browser handle it after all
    }).catch(() => { location.href = href; });
  }, true);

  function apply(st) {
    const s = Object.assign({}, ADM_DEFAULTS, st.settings || {});
    const c = st.admClient || {};
    magnetsOn = !!(s.enabled && s.magnets !== false && c.online && c.approved);
    enabled = !!(s.enabled && s.panel && !(s.panelOffSites || []).includes(HOST));
    watch(enabled);
  }
  const state = {};
  chrome.storage.local.get(["settings", "admClient"]).then((st) => { Object.assign(state, st); apply(state); }).catch(() => {});
  chrome.storage.onChanged.addListener((ch, area) => {
    if (area !== "local" || !(ch.settings || ch.admClient)) return;
    if (ch.settings) state.settings = ch.settings.newValue;
    if (ch.admClient) state.admClient = ch.admClient.newValue;
    apply(state);
  });

  // ---------- "download all links" -------------------------------------------------------------
  chrome.runtime.onMessage.addListener((msg, _sender, reply) => {
    if (msg.type !== "collectLinks") return;
    const seen = new Set();
    const links = [];
    let scope = document;
    if (msg.selectionOnly) {
      const sel = getSelection();
      if (sel && sel.rangeCount) {
        const frag = sel.getRangeAt(0).cloneContents();
        const div = document.createElement("div");
        div.appendChild(frag);
        scope = div;
      }
    }
    const add = (url, text) => {
      try {
        const u = new URL(url, location.href);
        if (!/^https?:$/.test(u.protocol)) return;
        u.hash = "";
        const s = u.toString();
        if (seen.has(s)) return;
        seen.add(s);
        links.push({ url: s, title: (text || "").trim().slice(0, 120) });
      } catch (e) { /* */ }
    };
    scope.querySelectorAll("a[href]").forEach(a => add(a.getAttribute("href"), a.textContent));
    scope.querySelectorAll("video[src], audio[src], source[src]").forEach(m => add(m.getAttribute("src"), ""));
    scope.querySelectorAll("img[src]").forEach(i => add(i.getAttribute("src"), i.alt));
    reply({ links: links.slice(0, 2000), title: document.title });
  });
})();
