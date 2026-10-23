#!/usr/bin/env python3
"""Talks to the Passwords API exactly like the NextcloudPasswords / Murena
Passwords Android client, using the real libsodium library (via ctypes).

Usage: passwords_client_check.py <base-url> <user> <password> <master-password> [expected-label]

With expected-label it also checks that an existing entry with that label
(for example one created by the web page) can be decrypted.

It solves the PWDv1 challenge, opens a session, decrypts the CSEv1 keychain,
stores an encrypted password like the Murena backup integration does, reads
it back and decrypts it. Exits non-zero on any mismatch.
"""
import base64
import ctypes
import ctypes.util
import json
import sys
import urllib.error
import urllib.request

lib = ctypes.util.find_library("sodium")
if not lib:
    print("SKIP: libsodium not found")
    sys.exit(77)
sodium = ctypes.CDLL(lib)
if sodium.sodium_init() < 0:
    sys.exit("sodium_init failed")

sodium.crypto_pwhash_opslimit_interactive.restype = ctypes.c_size_t
sodium.crypto_pwhash_memlimit_interactive.restype = ctypes.c_size_t
sodium.crypto_pwhash_alg_argon2id13.restype = ctypes.c_int
OPS = sodium.crypto_pwhash_opslimit_interactive()
MEM = sodium.crypto_pwhash_memlimit_interactive()
ALG = sodium.crypto_pwhash_alg_argon2id13()


def generichash(msg, key, outlen=64):
    out = ctypes.create_string_buffer(outlen)
    rc = sodium.crypto_generichash(out, ctypes.c_size_t(outlen), msg, ctypes.c_ulonglong(len(msg)),
                                   key, ctypes.c_size_t(len(key)))
    assert rc == 0, "generichash failed"
    return out.raw


def pwhash(password, salt, outlen=32):
    out = ctypes.create_string_buffer(outlen)
    rc = sodium.crypto_pwhash(out, ctypes.c_ulonglong(outlen), password, ctypes.c_ulonglong(len(password)),
                              salt, ctypes.c_ulonglong(OPS), ctypes.c_size_t(MEM), ctypes.c_int(ALG))
    assert rc == 0, "pwhash failed"
    return out.raw


def secretbox_open(cipher, nonce, key):
    out = ctypes.create_string_buffer(len(cipher) - 16)
    rc = sodium.crypto_secretbox_open_easy(out, cipher, ctypes.c_ulonglong(len(cipher)), nonce, key)
    if rc != 0:
        raise ValueError("could not open box")
    return out.raw


def secretbox(msg, nonce, key):
    out = ctypes.create_string_buffer(len(msg) + 16)
    rc = sodium.crypto_secretbox_easy(out, msg, ctypes.c_ulonglong(len(msg)), nonce, key)
    assert rc == 0
    return out.raw


def randombytes(n):
    buf = ctypes.create_string_buffer(n)
    sodium.randombytes_buf(buf, ctypes.c_size_t(n))
    return buf.raw


base, user, password, master = sys.argv[1:5]
expected_label = sys.argv[5] if len(sys.argv) > 5 else None
auth = "Basic " + base64.b64encode(f"{user}:{password}".encode()).decode()
session = None


def call(method, path, body=None, expect=200):
    url = base + "/index.php/apps/passwords/api/1.0/" + path
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Authorization", auth)
    req.add_header("OCS-APIRequest", "true")
    if data is not None:
        req.add_header("Content-Type", "application/json")
    if session:
        req.add_header("x-api-session", session)
    try:
        resp = urllib.request.urlopen(req)
        code, raw, headers = resp.status, resp.read(), resp.headers
    except urllib.error.HTTPError as e:
        code, raw, headers = e.code, e.read(), e.headers
    if code != expect:
        sys.exit(f"{method} {path}: HTTP {code}, expected {expect}: {raw[:300]!r}")
    return (json.loads(raw) if raw else None), headers


# 1. challenge
req, _ = call("GET", "session/request")
salts = [bytes.fromhex(s) for s in req["challenge"]["salts"]]
assert len(salts) == 3, req

# wrong master password must be refused
gh = generichash(b"wrong password!" + salts[0], salts[1])
call("POST", "session/open", {"challenge": pwhash(gh, salts[2]).hex()}, expect=401)

# 2. solve and open session (PWDv1Challenge.solve)
gh = generichash(master.encode() + salts[0], salts[1])
secret = pwhash(gh, salts[2]).hex()
opened, headers = call("POST", "session/open", {"challenge": secret})
session = headers.get("x-api-session")
assert session, "no session header"

# 3. decrypt keychain (CSEv1Keychain.decryptJson)
blob = bytes.fromhex(opened["keys"]["CSEv1r1"])
key = pwhash(master.encode(), blob[:16])
keychain = json.loads(secretbox_open(blob[40:], blob[16:40], key))
current = keychain["current"]
k = bytes.fromhex(keychain["keys"][current])
assert len(k) == 32


def enc(value):  # String.encryptValue
    nonce = randombytes(24)
    return nonce.hex() + secretbox(value.encode(), nonce, k).hex()


def dec(value):  # String.decryptValue
    raw = bytes.fromhex(value)
    return secretbox_open(raw[24:], raw[:24], k).decode()


# 4. settings like the Android app
settings, _ = call("POST", "settings/get", ["user.password.security.hash", "user.encryption.cse", "user.session.lifetime", "server.theme.color.primary"])
assert settings["user.encryption.cse"] == 1, settings

# 5. create the backup key entry like BackupAppService
backup_key = randombytes(48).hex()[:64]
fields = {"password": backup_key, "label": "Murena Device Backups", "username": "Murena Backups",
          "url": "android://foundation.e.backup", "notes": "BACKUP APP KEY: warning! don't modify manually",
          "customFields": json.dumps([{"label": "foundation.e.backup.key", "type": "data", "value": "murena-device-backup:v1"}])}
new = {name: enc(v) for name, v in fields.items()}
new.update({"hash": "0" * 40, "cseType": "CSEv1r1", "cseKey": current,
            "folder": "00000000-0000-0000-0000-000000000000", "edited": 0, "hidden": False, "favorite": False})
created, _ = call("POST", "password/create", new, expect=201)
call("POST", "settings/set", {"client.murena.backup.passwordId": created["id"]})

# 6. read it back
pinned, _ = call("POST", "settings/get", ["client.murena.backup.passwordId"])
assert pinned["client.murena.backup.passwordId"] == created["id"], pinned
shown, _ = call("POST", "password/show", {"id": created["id"]})
expected_keys = {"id", "created", "updated", "edited", "share", "shared", "revision", "label", "username",
                 "password", "notes", "customFields", "url", "status", "statusCode", "hash", "folder",
                 "cseKey", "cseType", "sseType", "client", "hidden", "trashed", "favorite", "editable"}
assert set(shown) == expected_keys, set(shown) ^ expected_keys
assert dec(shown["password"]) == backup_key
assert dec(shown["label"]) == "Murena Device Backups"
listed, _ = call("GET", "password/list")
assert created["id"] in [p["id"] for p in listed], listed
if expected_label:
    labels = [dec(p["label"]) for p in listed if p["cseType"] == "CSEv1r1"]
    assert expected_label in labels, labels

# 7. without a session, data is locked
session_saved, session = session, None
call("GET", "password/list", expect=412)
session = session_saved
call("GET", "session/keepalive")
call("GET", "session/close")
print("OK: challenge, session, keychain and encrypted password round trip work with libsodium")
