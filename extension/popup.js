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
  let text, cls;
  if (!c || !c.online) {
    text = "ADM isn't running. Downloads stay in the browser.";
    cls = "status bad";
  } else if (!c.approved) {
    text = "Not connected yet. Click Connect, then allow it in ADM.";
    cls = "status bad";
    $("connect").hidden = false;
  } else {
    text = "Connected to ADM " + (c.version || "");
    cls = "status ok";
  }
  s.className = cls;
  s.lastChild.textContent = text;
}

function msgRow(text, cls) {
  const d = document.createElement("div");
  d.className = (cls || "muted") + " pad";
  d.textContent = text;
  return d;
}

async function loadMedia() {
  const box = $("media");
  if (!tab || !/^https?:/.test(tab.url || "")) {
    box.replaceChildren(msgRow("Open a web page to see its videos."));
    return;
  }
  try {
    const r = await send({ type: "getMedia", tabId: tab.id });
    const usable = r.entries.filter((e) => e.media && !e.drm).length;
    $("count").textContent = usable ? String(usable) : "";
    if (!r.entries.length) {
      box.replaceChildren(msgRow("No video or audio yet. Start playing it, then open this again."));
      return;
    }
    box.replaceChildren(...r.entries.map((e) => {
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
          b.textContent = "Sending…";
          try {
            await send({ type: "download", entry: e, tabId: tab.id });
            b.textContent = "Sent";
          } catch (err) {
            b.disabled = false;
            b.textContent = "Download";
            label.textContent = err.message;
            label.className = "label err";
          }
        };
        row.append(b);
      }
      return row;
    }));
  } catch (err) {
    box.replaceChildren(msgRow(err.message, "err"));
  }
}

async function init() {
  // everything below starts at once; nothing waits for the connection check
  const tabP = chrome.tabs.query({ active: true, currentWindow: true });
  const [s, cached] = await Promise.all([admGetSettings(), chrome.storage.local.get("admClient")]);
  for (const k of ["enabled", "intercept", "panel"]) {
    $(k).checked = !!s[k];
    $(k).onchange = () => admSaveSettings({ [k]: $(k).checked });
  }
  if (cached.admClient) setStatus(cached.admClient); // last known state, replaced in a moment
  $("options").onclick = (e) => { e.preventDefault(); chrome.runtime.openOptionsPage(); };
  $("connect").onclick = async () => {
    $("status").lastChild.textContent = "Switch to the ADM window and click Yes…";
    const r = await send({ type: "connect" });
    setStatus(r.client);
    loadMedia();
  };
  $("all").onclick = async () => {
    try {
      const r = await send({ type: "downloadAll", tabId: tab.id });
      $("all").textContent = `Sent ${r.count} links`;
    } catch (err) {
      $("all").textContent = err.message.slice(0, 40);
    }
  };
  [tab] = await tabP;
  send({ type: "status", force: true }).then((st) => setStatus(st.client), () => setStatus(null));
  loadMedia();
}
init();
