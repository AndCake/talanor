// End-to-end check of the Passwords web page's crypto code (pwcrypto.mjs)
// against a running server, exactly as the browser uses it.
//
// Usage: node passwords_web_check.mjs <base-url> <user> <password> <master> <new-master> <assets-dir>
// Prints the label of the stored test entry on success.
import { pathToFileURL } from "node:url";

const [base, user, password, master, newMaster, assets] = process.argv.slice(2);
const sodium = (await import(pathToFileURL(assets + "/libsodium-wrappers.mjs"))).default;
const { createCrypto, isBackupKey, sha1Hex } = await import(pathToFileURL(assets + "/pwcrypto.mjs"));
await sodium.ready;
const C = createCrypto(sodium);

function fail(msg) {
  console.error("FAIL: " + msg);
  process.exit(1);
}

// 1. log in like a browser
const login = await fetch(base + "/index.php/login", {
  method: "POST", redirect: "manual",
  headers: { "Content-Type": "application/x-www-form-urlencoded" },
  body: new URLSearchParams({ user, password }),
});
const cookie = (login.headers.get("set-cookie") || "").split(";")[0];
if (login.status !== 303 || !cookie) fail("login " + login.status);

const page = await fetch(base + "/index.php/apps/passwords/", { headers: { cookie } });
const html = await page.text();
const csrf = (html.match(/data-csrf="([^"]+)"/) || [])[1];
if (!csrf) fail("no csrf token on the page");
const csp = page.headers.get("content-security-policy") || "";
if (!csp.includes("'wasm-unsafe-eval'") || csp.includes("'unsafe-eval'")) fail("CSP: " + csp);
const asset = await fetch(base + "/index.php/apps/passwords/js/libsodium-sumo.mjs");
if (asset.status !== 200 || !asset.headers.get("content-type").startsWith("text/javascript")) fail("asset " + asset.status);

let session = null;
async function api(method, route, body, expect = 200) {
  const headers = { cookie, requesttoken: csrf };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (session) headers["X-API-SESSION"] = session;
  const r = await fetch(base + "/index.php/apps/passwords/api/1.0/" + route, {
    method, headers, body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await r.text();
  if (r.status !== expect) fail(`${method} ${route}: ${r.status} ${text.slice(0, 200)}`);
  return { data: text ? JSON.parse(text) : null, headers: r.headers };
}

async function setup(payload, expect = 200) {
  const r = await fetch(base + "/index.php/apps/passwords/setup", {
    method: "POST", headers: { cookie, requesttoken: csrf, "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
  if (r.status !== expect) fail("setup " + r.status + " " + (await r.text()));
}

// Without the CSRF header the API refuses the cookie.
const noToken = await fetch(base + "/index.php/apps/passwords/api/1.0/session/request", { headers: { cookie } });
if (noToken.status !== 401) fail("API accepted cookie without token: " + noToken.status);

// 2. setup in the "browser"
const ch = C.createChallenge(master);
await setup({ salts: ch.salts, secret: ch.secret, keychain: C.encryptKeychain(master, C.newKeychain()) });
await setup({ salts: ch.salts, secret: ch.secret, keychain: "00" }, 400);

// 3. unlock
async function unlock(pw) {
  session = null;
  const { data: req } = await api("GET", "session/request");
  const opened = await api("POST", "session/open", { challenge: C.solveChallenge(pw, req.challenge.salts) });
  session = opened.headers.get("x-api-session");
  return { keychain: C.decryptKeychain(pw, opened.data.keys.CSEv1r1), salts: req.challenge.salts };
}
let { keychain, salts } = await unlock(master);

// 4. store a password from the web page
const label = "Web created " + Date.now();
await api("POST", "password/create", C.encryptPassword({ label, username: "alice", password: "s3cret-ü", url: "https://example.org", notes: "note" }, keychain), 201);
const { data: list } = await api("GET", "password/list");
const mine = list.map((p) => C.decryptPassword(p, keychain)).find((p) => p.label === label);
if (!mine || mine.password !== "s3cret-ü" || mine.notes !== "note") fail("round trip");
if (mine.hash !== sha1Hex("s3cret-ü")) fail("hash");
for (const p of list.map((p) => C.decryptPassword(p, keychain))) if (isBackupKey(p)) console.error("backup key present");

// 5. change the master password (wrong current secret is refused)
const ch2 = C.createChallenge(newMaster);
await setup({ salts: ch2.salts, secret: ch2.secret, keychain: C.encryptKeychain(newMaster, keychain), currentSecret: "00".repeat(32) }, 403);
await setup({ salts: ch2.salts, secret: ch2.secret, keychain: C.encryptKeychain(newMaster, keychain), currentSecret: C.solveChallenge(master, salts) });
({ keychain } = await unlock(newMaster));
const { data: list2 } = await api("GET", "password/list");
if (!list2.map((p) => C.decryptPassword(p, keychain)).some((p) => p.label === label)) fail("entry lost after master change");
console.log(label);
