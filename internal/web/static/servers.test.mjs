import { test } from "node:test";
import assert from "node:assert";
import {
  KEY, MAX, loadServers, addServer, normalizeAddress, pairTarget, signInTarget, nameFromHash,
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
  assert.equal(nameFromHash("#naam=Thuis%20bij%20Jansen"), "Thuis bij Jansen");
  assert.equal(nameFromHash("#x=1"), "");
  assert.equal(nameFromHash(""), "");
  assert.equal(nameFromHash("#naam=" + "a".repeat(100)).length, 64);
});
