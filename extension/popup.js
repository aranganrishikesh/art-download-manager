const $ = (id) => document.getElementById(id);
let tab = null;

async function send(msg) {
  const r = await chrome.runtime.sendMessage(msg);
  if (r && r.error) throw new Error(r.error);
  return r;
}

function setStatus(c) {
  const s = $("status");
  $("connect").hidden = true;
  if (!c.online) {
    s.textContent = "ADM app is not running (downloads stay in the browser)";
    s.className = "status bad";
  } else if (!c.approved) {
    s.textContent = "Not connected yet. Click Connect, then allow it in ADM.";
    s.className = "status bad";
    $("connect").hidden = false;
  } else {
    s.textContent = "Connected to ADM " + (c.version || "");
    s.className = "status ok";
  }
}

async function loadMedia() {
  const box = $("media");
  if (!tab || !/^https?:/.test(tab.url || "")) {
    box.innerHTML = '<div class="muted">Open a web page to see its videos.</div>';
    return;
  }
  try {
    const r = await send({ type: "getMedia", tabId: tab.id });
    box.innerHTML = "";
    if (!r.entries.length) {
      box.innerHTML = '<div class="muted">No video or audio detected yet. Start playing it, then reopen this.</div>';
      return;
    }
    for (const e of r.entries) {
      const row = document.createElement("div");
      row.className = "row" + (e.drm ? " off" : "");
      const label = document.createElement("div");
      label.className = "label";
      label.textContent = e.label;
      label.title = e.media ? e.media.url : "";
      row.append(label);
      if (e.media && !e.drm) {
        const b = document.createElement("button");
        b.textContent = "Download";
        b.onclick = async () => {
          b.disabled = true;
          try {
            await send({ type: "download", entry: e, tabId: tab.id });
            b.textContent = "Sent ✓";
          } catch (err) {
            b.disabled = false;
            label.textContent = err.message;
            label.className = "label err";
          }
        };
        row.append(b);
      }
      box.append(row);
    }
  } catch (err) {
    box.innerHTML = "";
    const d = document.createElement("div");
    d.className = "err";
    d.textContent = err.message;
    box.append(d);
  }
}

async function init() {
  [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  const s = await admGetSettings();
  for (const k of ["enabled", "intercept", "panel"]) {
    $(k).checked = !!s[k];
    $(k).onchange = () => admSaveSettings({ [k]: $(k).checked });
  }
  $("options").onclick = (e) => { e.preventDefault(); chrome.runtime.openOptionsPage(); };
  $("connect").onclick = async () => {
    $("status").textContent = "Switch to the ADM window and click Yes…";
    const r = await send({ type: "connect" });
    setStatus(r.client);
    loadMedia();
  };
  $("all").onclick = async () => {
    try {
      const r = await send({ type: "downloadAll", tabId: tab.id });
      $("all").textContent = `Sent ${r.count} links ✓`;
    } catch (err) {
      $("all").textContent = err.message.slice(0, 40);
    }
  };
  const st = await send({ type: "status", force: true });
  setStatus(st.client);
  loadMedia();
}
init();
