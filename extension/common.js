// Shared helpers (loaded by the service worker via importScripts, and by popup/options pages).
const ADM_DEFAULTS = {
  enabled: true,          // master switch
  intercept: true,        // take over browser downloads
  magnets: true,          // send magnet: links to ADM
  panel: true,            // show "Download this video" over players
  port: 6801,
  minKB: 0,
  captureExts: ["7z","aac","aif","aiff","apk","arj","avi","bin","bz2","cab","dmg","doc","docx","epub","exe","flac","flv",
    "gz","gzip","img","iso","jar","lzh","m4a","m4v","mkv","mov","mp3","mp4","mpa","mpe","mpeg","mpg","msi","msix","msu",
    "odp","ods","odt","ogg","ogv","opus","pdf","pkg","ppt","pptx","pps","qt","ra","rar","rm","rmvb","rpm","rtf","tar",
    "wav","webm","wma","wmv","xls","xlsx","xz","z","zip","zst","3gp","deb","appx","asf","mpa","oga","torrent"],
  neverSites: [],         // hostnames whose downloads stay in the browser
  panelOffSites: []       // hostnames where the video panel is hidden
};

function admFmtSize(n) {
  if (!n || n < 0) return "";
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i ? n.toFixed(1) : n) + " " + u[i];
}

function admHost(url) {
  try { return new URL(url).hostname; } catch (e) { return ""; }
}

async function admGetSettings() {
  const s = await chrome.storage.local.get("settings");
  return Object.assign({}, ADM_DEFAULTS, s.settings || {});
}

async function admSaveSettings(patch) {
  const cur = await admGetSettings();
  const next = Object.assign(cur, patch);
  await chrome.storage.local.set({ settings: next });
  return next;
}
