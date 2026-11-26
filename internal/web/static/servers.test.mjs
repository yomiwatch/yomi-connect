import { test } from "node:test";
import assert from "node:assert";
import {
  KEY, MAX, loadServers, addServer, normalizeAddress, pairTarget, signInTarget, nameFromHash, serverRow,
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
    { url: "https://b.example", name: "Thuis", lastUsed: 1 },
  ];
  const r = addServer(list, { url: "https://b.example", name: "" }, 5);
  assert.equal(r[0].url, "https://b.example");
  assert.equal(r[0].name, "Thuis");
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
  assert.equal(normalizeAddress("abc.s.yomi.watch:8098"), "https://abc.s.yomi.watch:8098");
  assert.equal(normalizeAddress("HTTPS://Media.Example/x?y"), "https://media.example");
  assert.equal(normalizeAddress("https://media.example:443"), "https://media.example");
  // The link from an invitation works as is: only its server is kept.
  assert.equal(normalizeAddress("https://abc123.s.yomi.watch:8098/uitnodiging/XYZ"), "https://abc123.s.yomi.watch:8098");
  assert.equal(normalizeAddress("http://x.example"), null);
  assert.equal(normalizeAddress(""), null);
  assert.equal(normalizeAddress("   "), null);
  assert.equal(normalizeAddress("javascript:alert(1)"), null);
  assert.equal(normalizeAddress("a b"), null);
});

test("builds the targets", () => {
  assert.equal(pairTarget("https://a.example", "K7MQ2F"), "https://a.example/koppelen?code=K7MQ2F");
  assert.equal(signInTarget("https://a.example"), "https://a.example/inloggen");
});

test("reads the name from the fragment", () => {
  assert.equal(nameFromHash("#name=Thuis%20bij%20Jansen"), "Thuis bij Jansen");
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
  const a = { url: "https://a.example:8098", name: "Thuis", lastUsed: 5 };
  const b = { url: "https://b.example", name: "Oma", lastUsed: 4 };
  const c = { url: "https://c.example", name: "", lastUsed: 3 };
  assert.deepEqual(serverRow(a, 0, "laatst gebruikt"), { name: "Thuis", detail: "a.example:8098 · laatst gebruikt" });
  assert.deepEqual(serverRow(b, 1, "laatst gebruikt"), { name: "Oma", detail: "b.example" });
  assert.deepEqual(serverRow(c, 2, "last used"), { name: "c.example", detail: "" });
  assert.deepEqual(serverRow(c, 0, "last used"), { name: "c.example", detail: "last used" });
  assert.deepEqual(serverRow(a, 0, ""), { name: "Thuis", detail: "a.example:8098" });
});
