// Remembered servers and address handling for the Connect pages. Pure
// functions; the only I/O is the storage object the caller passes in.
export const KEY = "yomi.servers", MAX = 10;

/**
 * [{url, name, lastUsed}] from storage; [] on missing/invalid JSON or a
 * throwing storage. An entry whose url is not exactly what normalizeAddress
 * makes of it is dropped (defense in depth: only https origins become links).
 */
export function loadServers(storage) {
  try {
    const list = JSON.parse(storage.getItem(KEY));
    if (!Array.isArray(list)) return [];
    return list
      .filter((s) => s && typeof s.url === "string" && s.url && normalizeAddress(s.url) === s.url)
      .map((s) => ({
        url: s.url,
        name: typeof s.name === "string" ? s.name : "",
        lastUsed: Number.isFinite(s.lastUsed) ? s.lastUsed : 0,
      }))
      .slice(0, MAX);
  } catch {
    return [];
  }
}

/** Adds or moves url to the front with lastUsed = now; name kept when the new one is empty; at most MAX. */
export function addServer(list, { url, name }, now) {
  const old = list.find((s) => s.url === url);
  const kept = name || (old && old.name) || "";
  const rest = list.filter((s) => s.url !== url);
  return [{ url, name: kept, lastUsed: now }, ...rest].slice(0, MAX);
}

/** Whether url is already in list (then /remember updates it without asking). */
export function isKnown(list, url) {
  return list.some((s) => s.url === url);
}

/** "abc.yomi.direct:8098" → "https://abc.yomi.direct:8098"; https only; path/query dropped; :443 dropped; garbage → null. */
export function normalizeAddress(input) {
  let s = String(input ?? "").trim();
  if (!s) return null;
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(s)) {
    if (!/^https:\/\//i.test(s)) return null;
  } else {
    s = "https://" + s;
  }
  try {
    const u = new URL(s);
    if (u.protocol !== "https:" || !isHost(u.hostname) || u.username || u.password) return null;
    return u.origin; // lower-case host, default port dropped, no path or query
  } catch {
    return null;
  }
}

/**
 * Whether h (a URL's hostname) is a DNS name, an IPv4 address or a
 * bracketed IPv6 address. new URL() alone is not enough: Chrome's parser is
 * laxer than the standard and makes "not a url!!" the host "not%20a%20url!!".
 */
export function isHost(h) {
  h = String(h ?? "");
  if (h.startsWith("[")) return /^\[[0-9a-f:.]*:[0-9a-f:.]*\]$/i.test(h);
  if (h.length > 253) return false;
  const labels = h.split(".");
  if (labels.every((l) => /^[0-9]+$/.test(l))) {
    return labels.length === 4 && labels.every((l) => l === String(Number(l)) && Number(l) <= 255);
  }
  return labels.every((l) => /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/i.test(l));
}

/** `${server}/web/pair?code=${code}` */
export function pairTarget(server, code) {
  return `${server}/web/pair?code=${encodeURIComponent(code)}`;
}

/** `${server}/web/login` */
export function signInTarget(server) {
  return `${server}/web/login`;
}

/** The name from a fragment "#name=…" (decoded, trimmed, at most 64 characters), else "". */
export function nameFromHash(hash) {
  try {
    const v = new URLSearchParams(String(hash || "").replace(/^#/, "")).get("name");
    return v ? Array.from(v.trim()).slice(0, 64).join("") : "";
  } catch {
    return "";
  }
}

function hostOf(url) {
  try { return new URL(url).host; } catch { return url; }
}

/**
 * The texts of a remembered-server row (C11): the name (the address when
 * there is none) and below it the address, followed by " · last used" on
 * the first row only (the list is most recent first).
 */
export function serverRow(s, index, lastUsedLabel) {
  const host = hostOf(s.url);
  const parts = [];
  if (s.name) parts.push(host);
  if (index === 0 && lastUsedLabel) parts.push(lastUsedLabel);
  return { name: s.name || host, detail: parts.join(" · ") };
}
