// Page glue for the Connect pages. Everything stays in this browser: the
// list of servers is in localStorage and no request goes anywhere from here.
import {
  loadServers, addServer, isKnown, normalizeAddress, pairTarget, signInTarget, nameFromHash, serverRow,
} from "./servers.js";

// The "Back" button (#go-back) of the /remember refusal page is hidden in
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

function renderServers(list, target) {
  const section = document.getElementById("servers-section");
  const ul = document.getElementById("servers");
  if (!section || !ul || !list.length) return;
  // Under a list the field is the other choice: its label says so.
  const label = document.getElementById("address-label");
  if (label && label.dataset.withServers) label.textContent = label.dataset.withServers;
  const lastUsed = ul.dataset.lastUsed || "";
  list.forEach((s, i) => {
    const row = serverRow(s, i, lastUsed);
    const li = document.createElement("li");
    const a = document.createElement("a");
    a.className = "server";
    a.href = target(s.url);
    const name = document.createElement("span");
    name.className = "server-name";
    name.textContent = row.name;
    a.append(name);
    // The address and the "last used" label side by side, without a
    // separator glyph; a hidden comma keeps them apart for screen readers.
    if (row.host || row.label) {
      const detail = document.createElement("span");
      detail.className = "server-detail";
      if (row.host) {
        const host = document.createElement("span");
        host.className = "server-host";
        host.textContent = row.host;
        detail.append(host);
      }
      if (row.label) {
        if (row.host) {
          const comma = document.createElement("span");
          comma.className = "sr-only";
          comma.textContent = ", ";
          detail.append(comma);
        }
        const badge = document.createElement("span");
        badge.className = "badge";
        badge.textContent = row.label;
        detail.append(badge);
      }
      a.append(detail);
    }
    li.append(a);
    ul.append(li);
  });
  section.hidden = false;
}

function wireAddress(target) {
  const form = document.getElementById("address-form");
  const input = document.getElementById("address");
  const empty = document.getElementById("address-empty");
  const error = document.getElementById("address-error");
  if (!form || !input) return;
  const clear = () => {
    if (empty) empty.hidden = true;
    if (error) error.hidden = true;
    input.removeAttribute("aria-invalid");
  };
  form.addEventListener("submit", (e) => {
    e.preventDefault();
    const server = normalizeAddress(input.value);
    if (!server) {
      clear();
      const shown = input.value.trim() === "" ? empty : error;
      if (shown) shown.hidden = false;
      input.setAttribute("aria-invalid", "true");
      input.focus();
      return;
    }
    location.assign(target(server));
  });
  input.addEventListener("input", clear);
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
  remember(meta("yomi-server"), meta("yomi-back"));
}

// The remember pass. A server already in this browser's list is updated and
// the page goes straight back. A new one is only added after the visitor
// confirms it: anyone can send a /remember link for a server they run, and
// a silent add would put it at the top of the list ("last used") for the
// next TV pairing.
function remember(server, dest) {
  const s = store();
  const name = nameFromHash(location.hash);
  const save = () => {
    try {
      if (s && server) {
        s.setItem("yomi.servers", JSON.stringify(addServer(loadServers(s), { url: server, name }, Date.now())));
      }
    } catch { /* storage unavailable: just continue */ }
  };
  const go = () => { if (dest) location.replace(dest); };
  let known = false;
  try { known = !!(s && server && isKnown(loadServers(s), server)); } catch { /* treat as new */ }
  const ask = document.getElementById("remember-ask");
  if (known || !s || !server || !ask) {
    if (known) save();
    go();
    return;
  }
  let host = server;
  try { host = new URL(server).host; } catch { /* keep the origin */ }
  document.getElementById("remember-name").textContent = name || host;
  document.getElementById("remember-host").textContent = name ? host : "";
  const wait = document.getElementById("remember-wait");
  if (wait) wait.hidden = true;
  ask.hidden = false;
  document.getElementById("remember-yes").addEventListener("click", () => { save(); go(); });
  document.getElementById("remember-no").addEventListener("click", (e) => { e.preventDefault(); go(); });
}
