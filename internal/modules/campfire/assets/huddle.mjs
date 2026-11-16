// Voice huddles: one WebRTC connection to the server (an SFU), which
// forwards everyone's microphone. The server makes the offers; this side
// answers. Who is speaking is measured here from the audio itself.

const SPEAK_ON = 0.035;   // RMS level that counts as speaking
const SPEAK_HOLD = 450;   // ms to keep "speaking" after the level drops

/**
 * createHuddle returns the huddle controller.
 * opts: {api(path, body), client, me() -> user id, iceServers() -> [], changed(), toast(text)}
 */
export function createHuddle(opts) {
  const H = {
    room: 0, muted: false, connecting: false,
    speaking: new Set(),   // user ids
    pc: null, stream: null, ctx: null,
    meters: new Map(),     // user id -> {analyser, data, last}
    audios: new Map(),     // user id -> <audio>
    chain: Promise.resolve(),
    timer: 0,
  };
  const box = document.createElement('div');
  box.hidden = true;
  document.body.append(box);

  async function join(room) {
    if (H.room === room) return;
    if (H.room) await leave();
    if (!navigator.mediaDevices || !window.RTCPeerConnection) {
      opts.toast('This browser cannot make calls (it needs HTTPS or localhost).');
      return;
    }
    H.connecting = true;
    H.room = room;
    opts.changed();
    try {
      H.stream = await navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      });
    } catch (e) {
      reset();
      opts.toast(e && e.name === 'NotAllowedError'
        ? 'The microphone is blocked. Allow it in the browser to join the huddle.'
        : 'No microphone could be opened.');
      return;
    }
    if (H.room !== room) { stopStream(); return; } // left while asking
    H.ctx = new (window.AudioContext || window.webkitAudioContext)();
    meter(opts.me(), H.stream);
    const pc = new RTCPeerConnection({ iceServers: opts.iceServers() });
    H.pc = pc;
    for (const t of H.stream.getAudioTracks()) {
      t.enabled = !H.muted;
      pc.addTrack(t, H.stream);
    }
    pc.ontrack = (e) => {
      const stream = e.streams[0];
      const m = stream && /^u(\d+)$/.exec(stream.id);
      if (!m) return;
      const uid = +m[1];
      let el = H.audios.get(uid);
      if (!el) {
        el = new Audio();
        el.autoplay = true;
        box.append(el);
        H.audios.set(uid, el);
      }
      el.srcObject = stream;
      el.play().catch(() => {});
      meter(uid, stream);
    };
    pc.onicecandidate = (e) => {
      if (e.candidate) opts.api('huddle/ice', { room, client: opts.client, candidate: e.candidate.toJSON() }).catch(() => {});
    };
    pc.onconnectionstatechange = () => {
      if (pc !== H.pc) return;
      if (pc.connectionState === 'connected') { H.connecting = false; opts.changed(); }
      if (pc.connectionState === 'failed') {
        opts.toast('The call connection failed. The server may need its huddle port opened.');
        leave();
      }
    };
    H.timer = setInterval(measure, 120);
    try {
      await opts.api('huddle/join', { room, client: opts.client });
    } catch (e) {
      opts.toast(e.message);
      reset();
    }
  }

  // Offers are applied one after the other.
  function onOffer(d) {
    if (d.room !== H.room || !H.pc) return;
    const pc = H.pc;
    H.chain = H.chain.then(async () => {
      if (pc !== H.pc) return;
      await pc.setRemoteDescription(d.sdp);
      const answer = await pc.createAnswer();
      await pc.setLocalDescription(answer);
      await opts.api('huddle/answer', { room: d.room, client: opts.client, sdp: pc.localDescription.toJSON() });
    }).catch((e) => console.error('huddle offer', e));
  }

  function onIce(d) {
    if (d.room !== H.room || !H.pc) return;
    const pc = H.pc;
    H.chain = H.chain.then(() => pc.addIceCandidate(d.candidate)).catch(() => {});
  }

  function onLeft(d) {
    if (d.room !== H.room) return;
    if (d.reason === 'elsewhere') opts.toast('You joined the huddle somewhere else.');
    else if (d.reason === 'removed') opts.toast('The huddle ended for you.');
    else if (d.reason === 'connection') opts.toast('The call connection was lost.');
    reset();
  }

  // After the event stream reconnected, ask again for a lost offer.
  function resync() {
    if (H.room && H.pc) opts.api('huddle/resync', { room: H.room, client: opts.client }).catch(() => reset());
  }

  async function leave() {
    if (!H.room) return;
    const client = opts.client;
    reset();
    await opts.api('huddle/leave', { client }).catch(() => {});
  }

  // leaveOnUnload tells the server when the page goes away.
  function leaveOnUnload(csrf) {
    if (!H.room) return;
    fetch('api/huddle/leave', {
      method: 'POST', keepalive: true, credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', requesttoken: csrf },
      body: JSON.stringify({ client: opts.client }),
    }).catch(() => {});
  }

  function toggleMute() {
    if (!H.room) return;
    H.muted = !H.muted;
    if (H.stream) for (const t of H.stream.getAudioTracks()) t.enabled = !H.muted;
    if (H.muted) H.speaking.delete(opts.me());
    opts.changed();
    opts.api('huddle/mute', { room: H.room, client: opts.client, muted: H.muted }).catch(() => {});
  }

  // forget drops the audio of people who left.
  function keepOnly(uids) {
    for (const [uid, el] of H.audios) {
      if (!uids.has(uid)) {
        el.srcObject = null;
        el.remove();
        H.audios.delete(uid);
        H.meters.delete(uid);
        H.speaking.delete(uid);
      }
    }
  }

  function meter(uid, stream) {
    if (!H.ctx) return;
    try {
      const src = H.ctx.createMediaStreamSource(stream);
      const analyser = H.ctx.createAnalyser();
      analyser.fftSize = 512;
      src.connect(analyser);
      H.meters.set(uid, { analyser, data: new Float32Array(analyser.fftSize), last: 0 });
    } catch { /* no meter: no speaking indicator */ }
  }

  function measure() {
    if (H.ctx && H.ctx.state === 'suspended') H.ctx.resume().catch(() => {});
    const now = performance.now();
    let changed = false;
    for (const [uid, m] of H.meters) {
      m.analyser.getFloatTimeDomainData(m.data);
      let sum = 0;
      for (const v of m.data) sum += v * v;
      const rms = Math.sqrt(sum / m.data.length);
      const mutedMe = uid === opts.me() && H.muted;
      if (rms > SPEAK_ON && !mutedMe) m.last = now;
      const on = now - m.last < SPEAK_HOLD;
      if (on !== H.speaking.has(uid)) {
        if (on) H.speaking.add(uid); else H.speaking.delete(uid);
        changed = true;
      }
    }
    if (changed) opts.changed();
  }

  function stopStream() {
    if (H.stream) for (const t of H.stream.getTracks()) t.stop();
    H.stream = null;
  }

  function reset() {
    clearInterval(H.timer);
    if (H.pc) { H.pc.onconnectionstatechange = null; H.pc.close(); }
    H.pc = null;
    stopStream();
    if (H.ctx) H.ctx.close().catch(() => {});
    H.ctx = null;
    keepOnly(new Set());
    H.meters.clear();
    H.speaking.clear();
    H.room = 0;
    H.muted = false;
    H.connecting = false;
    H.chain = Promise.resolve();
    opts.changed();
  }

  return { H, join, leave, leaveOnUnload, toggleMute, onOffer, onIce, onLeft, resync, keepOnly };
}
