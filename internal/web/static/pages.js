// Page glue for the Connect pages. Everything stays in this browser: the
// list of servers is in localStorage and no request goes anywhere from here.
import {
  loadServers, addServer, normalizeAddress, pairTarget, signInTarget, nameFromHash,
} from "./servers.js";

// The "Terug" button (#go-back) of the /onthoud refusal page is hidden in
// the HTML (without script it could not go back) and is shown here when
// there is a page to go back to.
const back = document.getElementById("go-back");
if (back && history.length > 1) {
  back.hidden = false;
  back.addEventListener("click", () => history.back());
}

function meta(name) {
  const m = document.querySelector(`meta[name="${name}"]`);
  return m ? m.getAttribute("content") || "" : "";
}

function store() {
  try { return window.localStorage; } catch { return null; }
}

function hostOf(url) {
  try { return new URL(url).host; } catch { return url; }
}

function renderServers(list, target) {
  const section = document.getElementById("servers-section");
  const ul = document.getElementById("servers");
  if (!section || !ul || !list.length) return;
  const label = ul.dataset.lastUsed || "";
  for (const s of list) {
    const li = document.createElement("li");
    const a = document.createElement("a");
    a.className = "server";
    a.href = target(s.url);
    const name = document.createElement("span");
    name.className = "server-name";
    name.textContent = s.name || hostOf(s.url);
    const host = document.createElement("span");
    host.className = "server-host";
    host.textContent = s.name ? hostOf(s.url) : "";
    a.append(name, host);
    if (s.lastUsed && label) {
      const when = document.createElement("span");
      when.className = "server-when";
      when.textContent = `${label} ${new Date(s.lastUsed).toLocaleDateString()}`;
      a.append(when);
    }
    li.append(a);
    ul.append(li);
  }
  section.hidden = false;
}

function wireAddress(target) {
  const form = document.getElementById("address-form");
  const input = document.getElementById("address");
  const error = document.getElementById("address-error");
  if (!form || !input) return;
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    const server = normalizeAddress(input.value);
    if (!server) {
      if (error) error.hidden = false;
      input.setAttribute("aria-invalid", "true");
      input.focus();
      return;
    }
    location.assign(target(server));
  });
  input.addEventListener("input", () => {
    if (error) error.hidden = true;
    input.removeAttribute("aria-invalid");
  });
}

function isApple() {
  const ua = navigator.userAgent || "";
  return /iPhone|iPad/.test(ua) || (/Macintosh/.test(ua) && navigator.maxTouchPoints > 1);
}

function list() {
  const s = store();
  return s ? loadServers(s) : [];
}

const page = document.body.dataset.page;
if (page === "pair" || page === "entry") {
  const code = meta("yomi-code");
  const target = page === "pair" ? (server) => pairTarget(server, code) : signInTarget;
  renderServers(list(), target);
  wireAddress(target);
  const hint = document.getElementById("iphone-hint");
  if (hint && isApple()) hint.hidden = false;
} else if (page === "remember") {
  const server = meta("yomi-server");
  const dest = meta("yomi-back");
  try {
    const s = store();
    if (s && server) {
      const next = addServer(loadServers(s), { url: server, name: nameFromHash(location.hash) }, Date.now());
      s.setItem("yomi.servers", JSON.stringify(next));
    }
  } catch { /* storage unavailable: just continue */ }
  if (dest) location.replace(dest);
}
