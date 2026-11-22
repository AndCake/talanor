// Passkeys: logging in (login page) and adding one (account page).
// The server speaks base64url for binary fields; WebAuthn wants buffers.

const enc = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const dec = (s) => {
  const b = atob(s.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((s.length + 3) % 4));
  return Uint8Array.from(b, (c) => c.charCodeAt(0)).buffer;
};

const supported = !!(window.PublicKeyCredential && navigator.credentials && window.isSecureContext);

async function post(url, body, token) {
  const headers = { 'Content-Type': 'application/json' };
  if (token) headers.requesttoken = token;
  const r = await fetch(url, { method: 'POST', credentials: 'same-origin', headers, body: JSON.stringify(body) });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || `Request failed (${r.status})`);
  return j;
}

function showError(el, msg) {
  if (!el) return;
  el.textContent = msg;
  el.hidden = !msg;
}

function credentialJSON(c) {
  const r = c.response;
  const out = { id: c.id, rawId: enc(c.rawId), type: c.type, response: { clientDataJSON: enc(r.clientDataJSON) } };
  if (r.attestationObject) out.response.attestationObject = enc(r.attestationObject);
  if (r.authenticatorData) out.response.authenticatorData = enc(r.authenticatorData);
  if (r.signature) out.response.signature = enc(r.signature);
  if (r.userHandle) out.response.userHandle = enc(r.userHandle);
  return out;
}

function niceError(e) {
  if (!e) return 'Something went wrong.';
  if (e.name === 'NotAllowedError' || e.name === 'AbortError') return ''; // cancelled
  if (e.name === 'InvalidStateError') return 'This passkey is already added.';
  if (e.name === 'SecurityError') return 'Passkeys only work when the server is opened with its domain name over HTTPS.';
  return e.message || String(e);
}

// --- login ---

const login = document.getElementById('passkey-login');
if (login && supported) {
  login.hidden = false;
  const endpoint = login.dataset.endpoint;
  const err = login.querySelector('.err');
  let autofill = null;

  const signIn = async (mediation) => {
    const opts = await post(endpoint, { step: 'options' });
    const pk = opts.publicKey;
    pk.challenge = dec(pk.challenge);
    const req = { publicKey: pk };
    if (mediation) {
      autofill = new AbortController();
      req.mediation = mediation;
      req.signal = autofill.signal;
    }
    const cred = await navigator.credentials.get(req);
    if (!cred) return;
    const res = await post(endpoint, { step: 'verify', id: opts.id, credential: credentialJSON(cred), redirect: login.dataset.redirect });
    location.href = res.location;
  };

  // Passkeys offered in the user name field's suggestions.
  if (PublicKeyCredential.isConditionalMediationAvailable) {
    PublicKeyCredential.isConditionalMediationAvailable().then((ok) => {
      if (ok) signIn('conditional').catch((e) => showError(err, niceError(e)));
    }).catch(() => {});
  }

  login.querySelector('button').addEventListener('click', async () => {
    showError(err, '');
    if (autofill) autofill.abort();
    autofill = null;
    try {
      await signIn('');
    } catch (e) {
      showError(err, niceError(e));
    }
  });
}

// --- account page ---

const add = document.getElementById('passkey-add');
const unsupported = document.getElementById('passkey-unsupported');
if (add && supported) {
  add.hidden = false;
  if (unsupported) unsupported.hidden = true;
  const err = add.querySelector('.err');
  add.addEventListener('submit', async (e) => {
    e.preventDefault();
    showError(err, '');
    const btn = add.querySelector('button');
    btn.disabled = true;
    try {
      const opts = await post(add.dataset.endpoint, { step: 'options', password: add.password.value }, add.dataset.csrf);
      const pk = opts.publicKey;
      pk.challenge = dec(pk.challenge);
      pk.user.id = dec(pk.user.id);
      for (const c of pk.excludeCredentials || []) c.id = dec(c.id);
      const cred = await navigator.credentials.create({ publicKey: pk });
      await post(add.dataset.endpoint, { step: 'verify', id: opts.id, name: add.name.value, credential: credentialJSON(cred) }, add.dataset.csrf);
      location.href = location.pathname + '?msg=' + encodeURIComponent('The passkey was added.') + '#passkeys';
    } catch (e) {
      showError(err, niceError(e) || 'Adding the passkey was cancelled.');
    } finally {
      btn.disabled = false;
    }
  });
}
