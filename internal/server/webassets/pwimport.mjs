// Password import: reads the CSV export of another password manager in the
// browser and turns it into entries for the Passwords app. Pure functions, no
// DOM, so they can be tested with Deno (web/passwords/pwimport_test.js).

// parseCSV reads RFC 4180 CSV (quotes, doubled quotes, line breaks inside
// quotes, CRLF, BOM). The delimiter (comma, semicolon or tab) is taken from
// the first line. Returns an array of rows (arrays of strings); blank lines
// are skipped.
export function parseCSV(text) {
  if (text.charCodeAt(0) === 0xfeff) text = text.slice(1);
  const delim = detectDelimiter(text);
  const rows = [];
  let row = [], field = "", quoted = false, i = 0, wasQuoted = false;
  const endField = () => { row.push(field); field = ""; wasQuoted = false; };
  const endRow = () => {
    endField();
    if (row.length > 1 || row[0] !== "" || wasQuoted) rows.push(row);
    row = [];
  };
  for (; i < text.length; i++) {
    const c = text[i];
    if (quoted) {
      if (c === '"') {
        if (text[i + 1] === '"') { field += '"'; i++; } else quoted = false;
      } else field += c;
    } else if (c === '"' && field === "") {
      quoted = true; wasQuoted = true;
    } else if (c === delim) {
      endField();
    } else if (c === "\n" || c === "\r") {
      if (c === "\r" && text[i + 1] === "\n") i++;
      endRow();
    } else field += c;
  }
  if (quoted) throw new Error("The file ends inside a quoted field. It does not look like a complete CSV export.");
  if (field !== "" || row.length) endRow();
  return rows;
}

function detectDelimiter(text) {
  let line = "", quoted = false;
  for (const c of text) {
    if (c === '"') quoted = !quoted;
    if (!quoted && (c === "\n" || c === "\r")) break;
    line += c;
  }
  let best = ",", n = 0;
  for (const d of [",", ";", "\t"]) {
    let count = 0, q = false;
    for (const c of line) { if (c === '"') q = !q; else if (c === d && !q) count++; }
    if (count > n) { best = d; n = count; }
  }
  return best;
}

// Column names (lower case) that mean something, most specific first.
const COLUMNS = {
  label: ["name", "title", "account", "site name", "item name", "login_name"],
  url: ["url", "login_uri", "website", "web site", "uri", "origin", "login url", "site", "address"],
  username: ["username", "login_username", "login", "user", "user name", "login name", "email address", "email"],
  password: ["password", "login_password", "pass", "pwd"],
  notes: ["notes", "note", "extra", "comments", "comment", "description", "secure note"],
  folder: ["folder", "group", "grouping", "category", "vault", "collection", "group path"],
  favorite: ["favorite", "favourite", "fav", "starred"],
  totp: ["totp", "login_totp", "otpauth", "otp", "one-time password", "otp secret", "2fa"],
  fields: ["fields", "custom fields"],
  type: ["type", "item type"],
  modified: ["modifytime", "modified", "last modified", "date modified"],
};

const FORMATS = [
  { id: "bitwarden", name: "Bitwarden", has: ["login_uri", "login_username", "login_password"] },
  { id: "lastpass", name: "LastPass", has: ["grouping", "extra", "fav"] },
  { id: "proton", name: "Proton Pass", has: ["vault", "createtime", "modifytime"] },
  { id: "firefox", name: "Firefox", has: ["httprealm", "formactionorigin"] },
  { id: "dashlane", name: "Dashlane", has: ["title", "url", "username", "password", "note", "category"] },
  { id: "keepass", name: "KeePass", has: ["group", "title", "username", "password", "url", "notes"] },
  { id: "1password", name: "1Password", has: ["title", "password", "otpauth", "favorite"] },
  { id: "1password", name: "1Password", has: ["title", "password", "type", "url"] },
  { id: "chrome", name: "Chrome, Edge or Brave", has: ["name", "url", "username", "password", "note"] },
  { id: "apple", name: "Apple Passwords / iCloud Keychain", has: ["title", "url", "username", "password", "notes", "otpauth"] },
];

function detectFormat(headers) {
  const set = new Set(headers);
  for (const f of FORMATS) if (f.has.every((h) => set.has(h))) return f.name;
  return "CSV file";
}

// mapColumns finds the column index for each field.
function mapColumns(headers) {
  const idx = {};
  for (const [field, names] of Object.entries(COLUMNS)) {
    for (const n of names) {
      const i = headers.indexOf(n);
      if (i >= 0) { idx[field] = i; break; }
    }
  }
  // Both "username" and "email" columns (Proton, Dashlane): keep email as a fallback.
  const e = headers.indexOf("email");
  if (e >= 0 && idx.username !== e) idx.email = e;
  return idx;
}

export function hostOf(url) {
  try {
    const u = new URL(url.includes("://") ? url : "https://" + url);
    return u.hostname.replace(/^www\./, "");
  } catch { return ""; }
}

const TRUE = new Set(["1", "true", "yes", "y", "x", "favorite", "starred"]);

// parseFields reads Bitwarden's "fields" column ("name: value" per line).
function parseFields(text) {
  const out = [];
  for (const line of (text || "").split(/\r?\n/)) {
    const m = line.match(/^([^:]+):\s?(.*)$/);
    if (m && m[1].trim()) out.push({ label: m[1].trim(), type: "text", value: m[2] });
  }
  return out;
}

// otpSecret extracts the secret of an otpauth:// link, or returns the text.
function otpValue(v) {
  v = (v || "").trim();
  return v;
}

// importEntries turns CSV rows into entries:
// { label, username, password, url, notes, folder, favorite, customFields }.
// Returns { format, entries, skipped } or throws a readable error.
export function importEntries(rows) {
  if (!rows.length) throw new Error("The file is empty.");
  const headers = rows[0].map((h) => h.trim().toLowerCase());
  const idx = mapColumns(headers);
  if (idx.password === undefined && idx.username === undefined && idx.url === undefined) {
    throw new Error("No columns for user name, password or website were found. Is this a password export?");
  }
  const format = detectFormat(headers);
  const entries = [];
  let skipped = 0;
  for (const r of rows.slice(1)) {
    const get = (k) => (idx[k] === undefined ? "" : (r[idx[k]] || ""));
    const e = {
      label: get("label").trim(), username: get("username"), password: get("password"),
      url: get("url").trim(), notes: get("notes"), folder: get("folder").trim(),
      favorite: TRUE.has(get("favorite").trim().toLowerCase()), customFields: [],
    };
    if (!e.username && idx.email !== undefined) e.username = r[idx.email] || "";
    if (e.url === "android://" || e.url === "http://sn" || e.url === "http://") e.url = ""; // LastPass notes
    if (!e.label) e.label = hostOf(e.url) || e.username;
    if (!e.label && !e.password && !e.notes) { skipped++; continue; }
    if (!e.label) e.label = "(no name)";
    const totp = otpValue(get("totp"));
    if (totp) e.customFields.push({ label: "One-time password", type: "secret", value: totp });
    for (const f of parseFields(get("fields"))) e.customFields.push(f);
    // Bitwarden items that are not logins (cards, identities, notes) keep their type as a label prefix.
    const type = get("type").trim().toLowerCase();
    if (format === "Bitwarden" && type && type !== "login") e.label = e.label + " (" + type + ")";
    if (e.folder === "(none)" || e.folder === "Default" || e.folder === "Personal") e.folder = "";
    entries.push(e);
  }
  return { format, entries, skipped };
}

// Key used to find entries that are already in the vault (or twice in the file).
export function entryKey(e) {
  return [e.label, e.username, e.url, e.password].map((v) => (v || "").trim().toLowerCase()).join("\u0000");
}

// Password strength: a rough 0–4 score from length and character variety.
export function strength(pw) {
  if (!pw) return 0;
  let pool = 0;
  if (/[a-z]/.test(pw)) pool += 26;
  if (/[A-Z]/.test(pw)) pool += 26;
  if (/[0-9]/.test(pw)) pool += 10;
  if (/[^a-zA-Z0-9]/.test(pw)) pool += 32;
  const uniq = new Set(pw).size;
  const bits = Math.log2(pool || 1) * Math.min(pw.length, uniq * 2);
  if (bits < 28) return 1;
  if (bits < 50) return 2;
  if (bits < 72) return 3;
  return 4;
}
