import { test } from "node:test";
import assert from "node:assert";
import {
  KEY, MAX, loadServers, addServer, isKnown, normalizeAddress, isHost, pairTarget, signInTarget, nameFromHash, serverRow,
} from "./servers.js";

const mem = (v) => ({ getItem: (k) => (k === KEY ? v : null) });

test("adds a new server first", () => {
  const a = { url: "https://a.example", name: "A", lastUsed: 1 };
  const r = addServer([a], { url: "https://b.example", name: "" }, 2);
  assert.equal(r[0].url, "https://b.example");
  assert.equal(r[0].lastUsed, 2);
  assert.equal(r.length, 2);
});

test("moves a known server to the front and keeps its name", () => {
  const list = [
    { url: "https://a.example", name: "X", lastUsed: 1 },
    { url: "https://b.example", name: "Home", lastUsed: 1 },
  ];
  const r = addServer(list, { url: "https://b.example", name: "" }, 5);
  assert.equal(r[0].url, "https://b.example");
  assert.equal(r[0].name, "Home");
  assert.equal(r[0].lastUsed, 5);
  assert.equal(r.length, 2);
  assert.equal(addServer(list, { url: "https://b.example", name: "Nieuw" }, 6)[0].name, "Nieuw");
});

test("keeps at most ten", () => {
  let l = [];
  for (let i = 0; i < 15; i++) l = addServer(l, { url: `https://s${i}.example`, name: "" }, i);
  assert.equal(l.length, MAX);
  assert.equal(l[0].url, "https://s14.example");
});

test("survives broken storage", () => {
  assert.deepEqual(loadServers(mem("{")), []);
  assert.deepEqual(loadServers(mem(null)), []);
  assert.deepEqual(loadServers(mem('{"a":1}')), []);
  assert.deepEqual(loadServers({ getItem() { throw new Error("no"); } }), []);
  assert.deepEqual(loadServers(undefined), []);
  const ok = [{ url: "https://a.example", name: "A", lastUsed: 1 }];
  assert.deepEqual(loadServers(mem(JSON.stringify(ok))), ok);
});

test("normalizes typed addresses", () => {
  assert.equal(normalizeAddress("abc.yomi.direct:8098"), "https://abc.yomi.direct:8098");
  assert.equal(normalizeAddress("HTTPS://Media.Example/x?y"), "https://media.example");
  assert.equal(normalizeAddress("https://media.example:443"), "https://media.example");
  // The link from an invitation works as is: only its server is kept.
  assert.equal(normalizeAddress("https://abc123.yomi.direct:8098/invite/XYZ"), "https://abc123.yomi.direct:8098");
  assert.equal(normalizeAddress("http://x.example"), null);
  assert.equal(normalizeAddress(""), null);
  assert.equal(normalizeAddress("   "), null);
  assert.equal(normalizeAddress("javascript:alert(1)"), null);
  assert.equal(normalizeAddress("a b"), null);
});

// Chrome's URL parser is laxer than the standard (and Node): it turns
// "not a url!!" into the host "not%20a%20url!!" instead of failing. These are
// such hosts; normalizeAddress refuses them through isHost.
test("only real host names and addresses are hosts", () => {
  for (const h of ["abc.yomi.direct", "media.example", "nas", "xn--bcher-kva.example", "192.168.1.5", "[2001:db8::1]", "a-b.c-d.example"]) {
    assert.equal(isHost(h), true, h);
  }
  for (const h of ["not%20a%20url!!", "a%20b.example", "x!y.nl", "a_b.example", "-a.example", "a-.example", "a..b", ".example", "example.", "", "a".repeat(64) + ".example", "[nope]", "300.1.1.1"]) {
    assert.equal(isHost(h), false, h);
  }
});

test("builds the targets", () => {
  assert.equal(pairTarget("https://a.example", "K7MQ2F"), "https://a.example/web/pair?code=K7MQ2F");
  assert.equal(signInTarget("https://a.example"), "https://a.example/web/login");
});

test("reads the name from the fragment", () => {
  assert.equal(nameFromHash("#name=Home%20at%20Jansen"), "Home at Jansen");
  assert.equal(nameFromHash("#x=1"), "");
  assert.equal(nameFromHash(""), "");
  assert.equal(nameFromHash("#name=" + "a".repeat(100)).length, 64);
});

test("drops stored entries whose url is not a normalized address", () => {
  const good = { url: "https://a.example", name: "A", lastUsed: 1 };
  const stored = [
    good,
    { url: "javascript:alert(1)", name: "X", lastUsed: 1 },
    { url: "http://b.example", name: "", lastUsed: 1 },
    { url: "https://C.example/pad", name: "", lastUsed: 1 },
    { url: "https://d.example:443", name: "", lastUsed: 1 },
    { url: "d.example", name: "", lastUsed: 1 },
  ];
  assert.deepEqual(loadServers(mem(JSON.stringify(stored))), [good]);
});

test("only the first row says last used, after its address (C11)", () => {
  const a = { url: "https://a.example:8098", name: "Home", lastUsed: 5 };
  const b = { url: "https://b.example", name: "Grandma", lastUsed: 4 };
  const c = { url: "https://c.example", name: "", lastUsed: 3 };
  assert.deepEqual(serverRow(a, 0, "last used"), { name: "Home", host: "a.example:8098", label: "last used" });
  assert.deepEqual(serverRow(b, 1, "last used"), { name: "Grandma", host: "b.example", label: "" });
  assert.deepEqual(serverRow(c, 2, "last used"), { name: "c.example", host: "", label: "" });
  assert.deepEqual(serverRow(c, 0, "last used"), { name: "c.example", host: "", label: "last used" });
  assert.deepEqual(serverRow(a, 0, ""), { name: "Home", host: "a.example:8098", label: "" });
});

test("isKnown matches the exact origin only", () => {
  const list = [{ url: "https://a.example", name: "A", lastUsed: 1 }];
  assert.equal(isKnown(list, "https://a.example"), true);
  assert.equal(isKnown(list, "https://a.example:8443"), false);
  assert.equal(isKnown([], "https://a.example"), false);
});
