// sql_limits_test.js — a SQL call ends at its time limit or its signal.
//
// Run: node sdk/node/sql_limits_test.js
//
// A real HTTP server on loopback stands in for the slice: it answers every
// statement except one whose text is "HANG", which it holds until the caller
// gives up.

"use strict";

const http = require("http");

let failures = 0;
function check(what, ok, detail) {
  if (ok) {
    console.log(`  ✓ ${what}`);
    return;
  }
  console.log(`  ✗ ${what}${detail ? `: ${detail}` : ""}`);
  failures++;
}

const seen = [];
const held = new Set();
const server = http.createServer((req, res) => {
  let raw = "";
  req.on("data", (c) => (raw += c));
  req.on("end", () => {
    const body = JSON.parse(raw || "{}");
    seen.push({ path: req.url, sql: body.sql });
    if (body.sql === "HANG") {
      held.add(res);
      res.on("close", () => held.delete(res));
      return;
    }
    res.setHeader("Content-Type", "application/json");
    if (req.url === "/sql/query") res.end(JSON.stringify({ columns: ["n"], rows: [[1]] }));
    else if (req.url === "/sql/begin") res.end(JSON.stringify({ tx: "t1" }));
    else res.end("{}");
  });
});

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// What a call ends with, or "still waiting" after a bound no limit here reaches.
function outcome(call) {
  return Promise.race([
    call.then(
      (value) => ({ value }),
      (error) => ({ error }),
    ),
    sleep(2000).then(() => ({ waiting: true })),
  ]);
}

const said = (o) => (o.error ? `${o.error.name}: ${o.error.message}` : JSON.stringify(o));

server.listen(0, "127.0.0.1", async () => {
  process.env.BACKBONE_URL = `http://127.0.0.1:${server.address().port}`;
  const drift = require("./index.js");
  const db = drift.backbone.sql("main");

  console.log("Node SDK — a SQL call takes a time limit and can be cancelled");

  try {
    let o = await outcome(db.query("HANG", [], { timeoutMs: 100 }));
    check(
      "a time limit ends the call",
      o.error && o.error.name === "TimeoutError" && o.error.message.includes("may still have run"),
      said(o),
    );
    await sleep(50);
    check("the connection is closed, not kept", held.size === 0, `${held.size} still open`);

    const ctrl = new AbortController();
    setTimeout(() => ctrl.abort(), 100);
    o = await outcome(db.execute("HANG", [], { signal: ctrl.signal }));
    check(
      "a signal ends the call",
      o.error && o.error.name === "AbortError" && o.error.message.includes("may still have run"),
      said(o),
    );

    const before = seen.length;
    o = await outcome(db.execute("DELETE FROM t", [], { signal: ctrl.signal }));
    await sleep(50);
    check(
      "an aborted signal sends nothing",
      o.error && o.error.name === "AbortError" && o.error.message.includes("nothing was sent") && seen.length === before,
      said(o),
    );

    o = await outcome(db.query("SELECT 1", [], { timeoutMs: -1 }));
    check("a time limit no timer can keep is refused", o.error && o.error.message.includes("timeoutMs"), said(o));

    // Ten connections are all there are. A call waiting for one is ended at its
    // own limit, and its statement never goes out afterwards.
    const holding = new AbortController();
    const ten = Array.from({ length: 10 }, () => outcome(db.query("HANG", [], { signal: holding.signal })));
    await sleep(100);
    o = await outcome(db.execute("QUEUED", [], { timeoutMs: 100 }));
    check(
      "a call waiting for a connection ends at its limit",
      o.error && o.error.name === "TimeoutError" && o.error.message.includes("nothing was sent"),
      said(o),
    );
    holding.abort();
    await Promise.all(ten);
    o = await outcome(db.query("SELECT 1", [], { timeoutMs: 1000 }));
    await sleep(50);
    check("the connections are free again", o.value && o.value.length === 1, said(o));
    check("the ended call was never sent", !seen.some((s) => s.sql === "QUEUED"));

    const inside = new AbortController();
    const from = seen.length;
    setTimeout(() => inside.abort(), 100);
    o = await outcome(db.transaction((tx) => tx.execute("HANG"), { signal: inside.signal }));
    await sleep(50);
    check("a transaction's signal reaches its statements", o.error && o.error.name === "AbortError", said(o));
    check(
      "an aborted transaction is still rolled back",
      seen.slice(from).some((s) => s.path === "/sql/rollback"),
      seen.slice(from).map((s) => s.path).join(" "),
    );

    o = await outcome(db.transaction((tx) => tx.execute("HANG"), { timeoutMs: 100 }));
    check("a transaction's time limit reaches its statements", o.error && o.error.name === "TimeoutError", said(o));

    // THE CONTROL: with neither, a call waits.
    const plain = db.query("HANG");
    plain.catch(() => {});
    const early = await Promise.race([plain.then(() => "answered", () => "failed"), sleep(300).then(() => "waiting")]);
    check("a call with no limit still waits", early === "waiting", early);
  } catch (e) {
    check("no case threw", false, String(e));
  }

  console.log(failures === 0 ? "\n✅ every case passed" : `\n❌ ${failures} assertion(s) failed`);
  process.exit(failures === 0 ? 0 : 1);
});
