// Remembered servers and address handling for the Connect pages. Pure
// functions; the only I/O is the storage object the caller passes in.
export const KEY = "yomi.servers", MAX = 10;

/** [{url, name, lastUsed}] from storage; [] on missing/invalid JSON or a throwing storage. */
export function loadServers(storage) {
  try {
    const list = JSON.parse(storage.getItem(KEY));
    if (!Array.isArray(list)) return [];
    return list
      .filter((s) => s && typeof s.url === "string" && s.url)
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

/** "abc.s.yomi.watch:8098" → "https://abc.s.yomi.watch:8098"; https only; path/query dropped; :443 dropped; garbage → null. */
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
    if (u.protocol !== "https:" || !u.hostname || u.username || u.password) return null;
    return u.origin; // lower-case host, default port dropped, no path or query
  } catch {
    return null;
  }
}

/** `${server}/koppelen?code=${code}` */
export function pairTarget(server, code) {
  return `${server}/koppelen?code=${encodeURIComponent(code)}`;
}

/** `${server}/inloggen` */
export function signInTarget(server) {
  return `${server}/inloggen`;
}

/** The name from a fragment "#naam=…" (decoded, trimmed, at most 64 characters), else "". */
export function nameFromHash(hash) {
  try {
    const v = new URLSearchParams(String(hash || "").replace(/^#/, "")).get("naam");
    return v ? Array.from(v.trim()).slice(0, 64).join("") : "";
  } catch {
    return "";
  }
}
