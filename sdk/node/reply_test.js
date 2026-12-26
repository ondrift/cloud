// reply_test.js — the local server writes a reply as the declared format says.
//
// Run: node sdk/node/reply_test.js
//
// The cases are conformance/reply_cases.json, which every SDK is held to. Each
// one is served by the SDK's own local server and read over HTTP.

"use strict";

const http = require("http");
const path = require("path");

const { cases } = require(path.join(__dirname, "..", "conformance", "reply_cases.json"));
const drift = require("./index.js");

let failures = 0;
function check(what, ok, detail) {
  if (ok) {
    console.log(`  ✓ ${what}`);
    return;
  }
  console.log(`  ✗ ${what}${detail ? `: ${detail}` : ""}`);
  failures++;
}

// A port nothing holds: ask for any, then give it back.
function freePort() {
  return new Promise((resolve) => {
    const s = http.createServer();
    s.listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
  });
}

function get(port) {
  return new Promise((resolve, reject) => {
    const req = http.get({ host: "127.0.0.1", port, path: "/", agent: false }, (res) => {
      const chunks = [];
      res.on("data", (c) => chunks.push(c));
      res.on("end", () =>
        resolve({ status: res.statusCode, type: res.headers["content-type"] || null, body: Buffer.concat(chunks) }),
      );
    });
    req.on("error", reject);
  });
}

async function answered(port) {
  for (let i = 0; i < 100; i++) {
    try {
      return await get(port);
    } catch {
      await new Promise((r) => setTimeout(r, 20));
    }
  }
  throw new Error("the local server did not answer");
}

const same = (a, b) => require("util").isDeepStrictEqual(a, b);

(async () => {
  console.log("Node SDK — the local server writes the declared response format");
  let current;
  process.env.PORT = String(await freePort());
  delete process.env.DRIFT_RUNTIME;
  drift.run(async () => current.reply);
  const port = Number(process.env.PORT);

  try {
    for (const c of cases) {
      current = c;
      process.env.DRIFT_RESPONSE = c.response;
      const got = await answered(port);
      const bodyOk =
        "json" in c ? same(JSON.parse(got.body.toString("utf8")), c.json) : got.body.toString("utf8") === c.text;
      check(
        c.name,
        got.status === c.status && got.type === c.content_type && bodyOk,
        `${got.status} ${got.type} ${got.body.toString("utf8")}`,
      );
    }
  } catch (e) {
    check("no case threw", false, String(e));
  }

  console.log(failures === 0 ? "\n✅ every case passed" : `\n❌ ${failures} assertion(s) failed`);
  process.exit(failures === 0 ? 0 : 1);
})();
