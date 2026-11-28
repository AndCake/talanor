#!/usr/bin/env node
// Checks the Bitwarden API with the official Bitwarden CLI (@bitwarden/cli).
//
// Usage: node scripts/bitwarden_cli_check.mjs <base-url> <user> <password> [email]
//
// It logs in to the talanor web interface, clicks "Enable Bitwarden", creates
// the vault like the Bitwarden apps do (PBKDF2 master key, AES-CBC+HMAC user
// key, RSA key pair), then uses `bw` (via npx) to log in, create an item,
// sync, list and read it back. The user must not have a Bitwarden vault yet
// and needs an email address. Exits non-zero on any failure.
import { execFileSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const [base, user, password, emailArg] = process.argv.slice(2);
if (!base || !user || !password) {
  console.error("usage: bitwarden_cli_check.mjs <base-url> <user> <password> [email]");
  process.exit(2);
}
const bwURL = base.replace(/\/$/, "") + "/bitwarden";
const master = "check master password " + crypto.randomBytes(4).toString("hex");

// --- talanor web login + "Enable Bitwarden" ---
let cookie = "";
async function web(method, p, body) {
  const r = await fetch(base + p, {
    method, redirect: "manual",
    headers: { cookie, ...(body ? { "content-type": "application/x-www-form-urlencoded" } : {}) },
    body: body ? new URLSearchParams(body).toString() : undefined,
  });
  const sc = r.headers.get("set-cookie");
  if (sc) cookie = sc.split(";")[0];
  return [r.status, await r.text()];
}
await web("POST", "/index.php/login", { user, password });
if (!cookie) throw new Error("web login failed");
let [, page] = await web("GET", "/index.php/apps/passwords/");
const csrf = page.match(/name="csrf" value="([A-Za-z0-9]+)"/)?.[1];
[, page] = await web("POST", "/index.php/apps/passwords/", { csrf, action: "bw-enable" });
if (!page.includes("Registration is open")) throw new Error("could not enable Bitwarden: " + (page.match(/class="err">([^<]*)/)?.[1] ?? "?"));
const email = (emailArg ?? page.match(/open for <b>([^<]+)<\/b>/)[1]).toLowerCase();

// --- register like the apps ---
const iter = 600000;
const masterKey = crypto.pbkdf2Sync(master, email, iter, 32, "sha256");
const hash = crypto.pbkdf2Sync(masterKey, master, 1, 32, "sha256").toString("base64");
// HKDF-Expand (without extract) of the master key, one 32-byte block each.
const hkdfExpand = (prk, info) =>
  crypto.createHmac("sha256", prk).update(Buffer.concat([Buffer.from(info), Buffer.from([1])])).digest();
const stretched = Buffer.concat([hkdfExpand(masterKey, "enc"), hkdfExpand(masterKey, "mac")]);
function encString(key, plain) {
  const iv = crypto.randomBytes(16);
  const c = crypto.createCipheriv("aes-256-cbc", key.subarray(0, 32), iv);
  const ct = Buffer.concat([c.update(plain), c.final()]);
  const mac = crypto.createHmac("sha256", key.subarray(32)).update(Buffer.concat([iv, ct])).digest();
  return `2.${iv.toString("base64")}|${ct.toString("base64")}|${mac.toString("base64")}`;
}
const userKey = crypto.randomBytes(64);
const { publicKey, privateKey } = crypto.generateKeyPairSync("rsa", { modulusLength: 2048 });
const kdf = { kdfType: 0, iterations: iter, memory: null, parallelism: null };

async function api(p, body, accept) {
  const r = await fetch(bwURL + p, {
    method: "POST",
    headers: { "content-type": "application/json", ...(accept ? { accept } : {}) },
    body: JSON.stringify(body),
  });
  const t = await r.text();
  if (!r.ok) throw new Error(`${p}: ${r.status} ${t}`);
  return t;
}
const token = JSON.parse(await api("/identity/accounts/register/send-verification-email", { email, name: user }, "application/json"));
await api("/identity/accounts/register/finish", {
  email, emailVerificationToken: token,
  masterPasswordAuthentication: { kdf, salt: email, masterPasswordAuthenticationHash: hash },
  masterPasswordUnlock: { kdf, salt: email, masterKeyWrappedUserKey: encString(stretched, userKey) },
  userAsymmetricKeys: {
    publicKey: publicKey.export({ type: "spki", format: "der" }).toString("base64"),
    encryptedPrivateKey: encString(userKey, privateKey.export({ type: "pkcs8", format: "der" })),
  },
});
console.log(`registered ${email}`);

// --- official CLI ---
const appdata = fs.mkdtempSync(path.join(os.tmpdir(), "bwcli-"));
const env = { ...process.env, BITWARDENCLI_APPDATA_DIR: appdata, NODE_TLS_REJECT_UNAUTHORIZED: process.env.NODE_TLS_REJECT_UNAUTHORIZED ?? "1" };
function bw(...args) {
  const out = execFileSync("npx", ["-y", "@bitwarden/cli", ...args], { env, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
  return out.trim();
}
try {
  bw("config", "server", bwURL);
  env.BW_SESSION = bw("login", email, master, "--raw");
  console.log("bw login: ok");
  const tmpl = JSON.parse(bw("get", "template", "item"));
  tmpl.name = "talanor check";
  tmpl.notes = "created by bitwarden_cli_check";
  tmpl.login = { username: "checker", password: "s3cret-" + crypto.randomBytes(3).toString("hex"), uris: [{ uri: "https://example.com" }] };
  const created = JSON.parse(bw("create", "item", Buffer.from(JSON.stringify(tmpl)).toString("base64")));
  console.log("bw create item: ok", created.id);
  bw("sync");
  const items = JSON.parse(bw("list", "items", "--search", "talanor check"));
  if (items.length !== 1) throw new Error("expected 1 item, got " + items.length);
  const pw = bw("get", "password", created.id);
  if (pw !== tmpl.login.password) throw new Error(`password mismatch: ${pw}`);
  console.log("bw sync/list/get password: ok");
  const f = JSON.parse(bw("create", "folder", Buffer.from(JSON.stringify({ name: "Check folder" })).toString("base64")));
  created.folderId = f.id;
  bw("edit", "item", created.id, Buffer.from(JSON.stringify(created)).toString("base64"));
  if (JSON.parse(bw("get", "item", created.id)).folderId !== f.id) throw new Error("move to folder failed");
  bw("delete", "item", created.id);
  console.log("bw folder/edit/delete: ok");
  bw("logout");
  console.log("OK");
} catch (e) {
  console.error(e.stderr || e.message);
  process.exit(1);
} finally {
  fs.rmSync(appdata, { recursive: true, force: true });
}
