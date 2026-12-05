const $ = (id) => document.getElementById(id);
const lines = (s) => s.split(/\s+/).map(x => x.trim().toLowerCase()).filter(Boolean);

(async () => {
  const s = await admGetSettings();
  $("port").value = s.port;
  $("intercept").checked = s.intercept;
  $("panel").checked = s.panel;
  $("magnets").checked = s.magnets !== false;
  $("minKB").value = s.minKB;
  $("neverSites").value = (s.neverSites || []).join("\n");
  $("panelOffSites").value = (s.panelOffSites || []).join("\n");
  $("exts").textContent = (s.captureExts || []).map(x => x.toUpperCase()).join(" ");
  $("save").onclick = async () => {
    const port = parseInt($("port").value, 10);
    await admSaveSettings({
      port: port >= 1024 && port <= 65535 ? port : 6801,
      intercept: $("intercept").checked,
      panel: $("panel").checked,
      magnets: $("magnets").checked,
      minKB: Math.max(0, parseInt($("minKB").value, 10) || 0),
      neverSites: lines($("neverSites").value),
      panelOffSites: lines($("panelOffSites").value),
    });
    $("saved").textContent = "Saved ✓";
    setTimeout(() => ($("saved").textContent = ""), 2000);
  };
})();
