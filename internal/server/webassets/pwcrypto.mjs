// End-to-end encryption for the Passwords app, compatible with Nextcloud
// Passwords (PWDv1r1 challenge, CSEv1r1 keychain and fields) and the
// NextcloudPasswords / Murena Android app. All crypto runs on the client.
//
// Avoids crypto.subtle and crypto.randomUUID, which browsers only offer in
// secure contexts (servers reached over plain http on a LAN).

export const DEFAULT_FOLDER = "00000000-0000-0000-0000-000000000000";
export const CSE_TYPE = "CSEv1r1";
const ENCRYPTED_PASSWORD_FIELDS = ["label", "username", "password", "url", "notes", "customFields"];
const ENCRYPTED_FOLDER_FIELDS = ["label"];

export function createCrypto(sodium) {
  const OPS = sodium.crypto_pwhash_OPSLIMIT_INTERACTIVE;
  const MEM = sodium.crypto_pwhash_MEMLIMIT_INTERACTIVE;
  const ALG = sodium.crypto_pwhash_ALG_ARGON2ID13;
  const hex = sodium.to_hex;
  const unhex = sodium.from_hex;
  const utf8 = (s) => sodium.from_string(s);

  const concat = (a, b) => {
    const out = new Uint8Array(a.length + b.length);
    out.set(a, 0);
    out.set(b, a.length);
    return out;
  };

  const pwhash = (input, salt) => sodium.crypto_pwhash(32, input, salt, OPS, MEM, ALG);

  function uuid() {
    const b = sodium.randombytes_buf(16);
    b[6] = (b[6] & 0x0f) | 0x40;
    b[8] = (b[8] & 0x3f) | 0x80;
    const h = hex(b);
    return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
  }

  function checkMaster(master) {
    const n = [...master].length;
    if (n < 8 || n > 128) throw new Error("The master password must have between 8 and 128 characters.");
  }

  // PWDv1Challenge.solve
  function solveChallenge(master, saltsHex) {
    const [passwordSalt, genericHashKey, passwordHashSalt] = saltsHex.map(unhex);
    const gh = sodium.crypto_generichash(64, concat(utf8(master), passwordSalt), genericHashKey);
    return hex(pwhash(gh, passwordHashSalt));
  }

  function createChallenge(master) {
    checkMaster(master);
    const salts = [sodium.randombytes_buf(256), sodium.randombytes_buf(64), sodium.randombytes_buf(16)].map(hex);
    return { salts, secret: solveChallenge(master, salts) };
  }

  function newKeychain() {
    const id = uuid();
    return { keys: { [id]: hex(sodium.randombytes_buf(32)) }, current: id };
  }

  // CSEv1Keychain: hex(salt16 || nonce24 || secretbox(json))
  function encryptKeychain(master, keychain) {
    const salt = sodium.randombytes_buf(16);
    const nonce = sodium.randombytes_buf(24);
    const box = sodium.crypto_secretbox_easy(utf8(JSON.stringify(keychain)), nonce, pwhash(utf8(master), salt));
    return hex(concat(concat(salt, nonce), box));
  }

  function decryptKeychain(master, blobHex) {
    const raw = unhex(blobHex);
    const key = pwhash(utf8(master), raw.subarray(0, 16));
    let plain;
    try {
      plain = sodium.crypto_secretbox_open_easy(raw.subarray(40), raw.subarray(16, 40), key);
    } catch (e) {
      throw new Error("Wrong master password.");
    }
    const kc = JSON.parse(sodium.to_string(plain));
    if (!kc.keys || !kc.current || !kc.keys[kc.current]) throw new Error("The keychain is damaged.");
    return kc;
  }

  // String.encryptValue / decryptValue: hex(nonce) + hex(secretbox); empty stays empty
  function encryptValue(value, keychain) {
    if (!value) return value || "";
    const nonce = sodium.randombytes_buf(24);
    return hex(nonce) + hex(sodium.crypto_secretbox_easy(utf8(value), nonce, unhex(keychain.keys[keychain.current])));
  }

  function decryptValue(value, cseKey, keychain) {
    if (!value || !cseKey) return value || "";
    const key = keychain.keys[cseKey];
    if (!key) throw new Error("Unknown encryption key " + cseKey);
    const raw = unhex(value);
    return sodium.to_string(sodium.crypto_secretbox_open_easy(raw.subarray(24), raw.subarray(0, 24), unhex(key)));
  }

  function decryptObject(obj, keychain, fields) {
    if (obj.cseType !== CSE_TYPE) return { ...obj };
    const out = { ...obj };
    for (const f of fields) out[f] = decryptValue(obj[f], obj.cseKey, keychain);
    return out;
  }

  function encryptObject(plain, keychain, fields) {
    const out = { ...plain, cseType: CSE_TYPE, cseKey: keychain.current };
    for (const f of fields) out[f] = encryptValue(plain[f] || "", keychain);
    return out;
  }

  // The API object for password/create and password/update.
  function encryptPassword(p, keychain) {
    const obj = encryptObject({
      label: p.label || "", username: p.username || "", password: p.password || "",
      url: p.url || "", notes: p.notes || "", customFields: p.customFields || "[]",
    }, keychain, ENCRYPTED_PASSWORD_FIELDS);
    obj.hash = sha1Hex(p.password || "");
    obj.folder = p.folder || DEFAULT_FOLDER;
    obj.edited = Math.floor(Date.now() / 1000);
    obj.hidden = !!p.hidden;
    obj.favorite = !!p.favorite;
    if (p.id) {
      obj.id = p.id;
      obj.revision = p.revision;
    }
    return obj;
  }

  return {
    uuid, checkMaster, solveChallenge, createChallenge, newKeychain, encryptKeychain, decryptKeychain,
    encryptValue, decryptValue, encryptPassword,
    decryptPassword: (o, kc) => decryptObject(o, kc, ENCRYPTED_PASSWORD_FIELDS),
    decryptFolder: (o, kc) => decryptObject(o, kc, ENCRYPTED_FOLDER_FIELDS),
    encryptFolder: (f, kc) => encryptObject({ label: f.label || "", parent: f.parent || DEFAULT_FOLDER,
      edited: Math.floor(Date.now() / 1000), hidden: false, favorite: false }, kc, ENCRYPTED_FOLDER_FIELDS),
  };
}

// The Murena backup app keeps its key in this entry; it must not be changed.
export function isBackupKey(p) {
  return p.url === "android://foundation.e.backup" && p.label === "Murena Device Backups";
}

// Minimal SHA-1 (hex) for the password "hash" field, which the clients use
// to detect duplicates and breached passwords.
export function sha1Hex(str) {
  const msg = new TextEncoder().encode(str);
  const ml = msg.length;
  const withPad = new Uint8Array(((ml + 9 + 63) >> 6) << 6);
  withPad.set(msg);
  withPad[ml] = 0x80;
  const bits = ml * 8;
  const dv = new DataView(withPad.buffer);
  dv.setUint32(withPad.length - 8, Math.floor(bits / 2 ** 32));
  dv.setUint32(withPad.length - 4, bits >>> 0);
  let h0 = 0x67452301, h1 = 0xefcdab89, h2 = 0x98badcfe, h3 = 0x10325476, h4 = 0xc3d2e1f0;
  const w = new Uint32Array(80);
  for (let off = 0; off < withPad.length; off += 64) {
    for (let i = 0; i < 16; i++) w[i] = dv.getUint32(off + i * 4);
    for (let i = 16; i < 80; i++) {
      const x = w[i - 3] ^ w[i - 8] ^ w[i - 14] ^ w[i - 16];
      w[i] = (x << 1) | (x >>> 31);
    }
    let a = h0, b = h1, c = h2, d = h3, e = h4;
    for (let i = 0; i < 80; i++) {
      let f, k;
      if (i < 20) { f = (b & c) | (~b & d); k = 0x5a827999; }
      else if (i < 40) { f = b ^ c ^ d; k = 0x6ed9eba1; }
      else if (i < 60) { f = (b & c) | (b & d) | (c & d); k = 0x8f1bbcdc; }
      else { f = b ^ c ^ d; k = 0xca62c1d6; }
      const t = (((a << 5) | (a >>> 27)) + f + e + k + w[i]) >>> 0;
      e = d; d = c; c = (b << 30) | (b >>> 2); b = a; a = t;
    }
    h0 = (h0 + a) >>> 0; h1 = (h1 + b) >>> 0; h2 = (h2 + c) >>> 0; h3 = (h3 + d) >>> 0; h4 = (h4 + e) >>> 0;
  }
  return [h0, h1, h2, h3, h4].map((x) => x.toString(16).padStart(8, "0")).join("");
}
