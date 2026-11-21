// Voice huddles: one WebRTC connection to the server (an SFU), which
// forwards everyone's microphone and shared screens. The server makes the
// offers; this side answers. Who is speaking is measured here from the
// audio itself.
//
// Screen sharing and the camera (only inside a huddle): every offer names
// the transceivers meant for our screen ("video", its mid) and our camera
// ("camera"). Turning one on puts the track on it, switches it to sending
// and asks the server for a new offer, which this side answers with "send".
// Forwarded streams are named by kind: u<user> microphone, c<user> camera,
// s<user> screen.

const SPEAK_ON = 0.035;   // RMS level that counts as speaking
const SPEAK_HOLD = 450;   // ms to keep "speaking" after the level drops
const SCREEN_BITRATE = 2_500_000;
const CAMERA_BITRATE = 700_000;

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
    videos: new Map(),     // user id -> <video> of their shared screen
    cams: new Map(),       // user id -> <video> of their camera
    screen: null,          // our shared screen (MediaStream)
    camera: null,          // our camera (MediaStream)
    selfView: null,        // <video> of our camera
    videoMid: null,        // the transceiver for our screen
    cameraMid: null,       // the transceiver for our camera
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
      const m = stream && /^([usc])(\d+)$/.exec(stream.id);
      if (!m) return;
      const uid = +m[2];
      if (e.track.kind === 'video') {
        const map = m[1] === 'c' ? H.cams : H.videos;
        let v = map.get(uid);
        if (!v) {
          v = document.createElement('video');
          v.autoplay = true; v.muted = true; v.playsInline = true;
          map.set(uid, v);
        }
        v.srcObject = new MediaStream([e.track]);
        v.play().catch(() => {});
        e.track.addEventListener('ended', () => { if (map.get(uid) === v) { map.delete(uid); opts.changed(); } });
        opts.changed();
        return;
      }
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
      if (d.video) H.videoMid = d.video;
      if (d.camera) H.cameraMid = d.camera;
      const up = upTransceiver();
      if (up && H.screen) {
        const track = H.screen.getVideoTracks()[0];
        if (up.sender.track !== track) await up.sender.replaceTrack(track);
        up.direction = 'sendrecv';
      }
      const cam = camTransceiver();
      if (cam && H.camera) {
        const track = H.camera.getVideoTracks()[0];
        if (cam.sender.track !== track) await cam.sender.replaceTrack(track);
        cam.direction = 'sendrecv';
      }
      const answer = await pc.createAnswer();
      await pc.setLocalDescription(answer);
      await opts.api('huddle/answer', { room: d.room, client: opts.client, sdp: pc.localDescription.toJSON() });
      if (up && H.screen) limitBitrate(up.sender, SCREEN_BITRATE);
      if (cam && H.camera) limitBitrate(cam.sender, CAMERA_BITRATE);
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

  function upTransceiver() {
    if (!H.pc || !H.videoMid) return null;
    return H.pc.getTransceivers().find((t) => t.mid === H.videoMid) || null;
  }

  function camTransceiver() {
    if (!H.pc || !H.cameraMid) return null;
    return H.pc.getTransceivers().find((t) => t.mid === H.cameraMid) || null;
  }

  async function limitBitrate(sender, bitrate) {
    try {
      const p = sender.getParameters();
      if (!p.encodings || !p.encodings.length) return;
      p.encodings[0].maxBitrate = bitrate;
      await sender.setParameters(p);
    } catch { /* the browser decides */ }
  }

  const canShare = () => !!(navigator.mediaDevices && navigator.mediaDevices.getDisplayMedia) && !!H.room;

  async function toggleScreen() {
    if (H.screen) return stopScreen();
    if (!canShare() || !H.pc) return;
    const room = H.room;
    let stream;
    try {
      stream = await navigator.mediaDevices.getDisplayMedia({ video: { frameRate: { ideal: 15, max: 30 } }, audio: false });
    } catch (e) {
      if (e && e.name !== 'NotAllowedError' && e.name !== 'AbortError') opts.toast('The screen could not be shared.');
      return;
    }
    const track = stream.getVideoTracks()[0];
    const up = upTransceiver();
    if (H.room !== room || !track || !up) {
      for (const t of stream.getTracks()) t.stop();
      if (!up && H.room === room) opts.toast('The call is not ready yet. Please try again.');
      return;
    }
    track.contentHint = 'detail';
    track.addEventListener('ended', () => { if (H.screen === stream) stopScreen(); }); // "Stop sharing" of the browser
    H.screen = stream;
    try {
      await up.sender.replaceTrack(track);
      up.direction = 'sendrecv';
      await opts.api('huddle/screen', { room, client: opts.client, on: true });
    } catch (e) {
      opts.toast(e.message || 'The screen could not be shared.');
      stopScreen();
      return;
    }
    opts.changed();
  }

  function stopScreen() {
    if (!H.screen) return;
    for (const t of H.screen.getTracks()) t.stop();
    H.screen = null;
    const up = upTransceiver();
    if (up) up.sender.replaceTrack(null).catch(() => {});
    if (H.room) opts.api('huddle/screen', { room: H.room, client: opts.client, on: false }).catch(() => {});
    opts.changed();
  }

  const canCamera = () => !!(navigator.mediaDevices && navigator.mediaDevices.getUserMedia) && !!H.room;

  async function toggleCamera() {
    if (H.camera) return stopCamera();
    if (!canCamera() || !H.pc) return;
    const room = H.room;
    let stream;
    try {
      stream = await navigator.mediaDevices.getUserMedia({
        video: { width: { ideal: 640 }, height: { ideal: 480 }, frameRate: { ideal: 24, max: 30 }, facingMode: 'user' },
        audio: false,
      });
    } catch (e) {
      opts.toast(e && e.name === 'NotAllowedError'
        ? 'The camera is blocked. Allow it in the browser to turn it on.'
        : 'No camera could be opened.');
      return;
    }
    const track = stream.getVideoTracks()[0];
    const cam = camTransceiver();
    if (H.room !== room || !track || !cam) {
      for (const t of stream.getTracks()) t.stop();
      if (!cam && H.room === room) opts.toast('The call is not ready yet. Please try again.');
      return;
    }
    track.contentHint = 'motion';
    track.addEventListener('ended', () => { if (H.camera === stream) stopCamera(); }); // unplugged
    H.camera = stream;
    const v = document.createElement('video');
    v.autoplay = true; v.muted = true; v.playsInline = true;
    v.srcObject = stream;
    v.play().catch(() => {});
    H.selfView = v;
    try {
      await cam.sender.replaceTrack(track);
      cam.direction = 'sendrecv';
      await opts.api('huddle/camera', { room, client: opts.client, on: true });
    } catch (e) {
      opts.toast(e.message || 'The camera could not be turned on.');
      stopCamera();
      return;
    }
    opts.changed();
  }

  function stopCamera() {
    if (!H.camera) return;
    for (const t of H.camera.getTracks()) t.stop();
    H.camera = null;
    if (H.selfView) H.selfView.srcObject = null;
    H.selfView = null;
    const cam = camTransceiver();
    if (cam) cam.sender.replaceTrack(null).catch(() => {});
    if (H.room) opts.api('huddle/camera', { room: H.room, client: opts.client, on: false }).catch(() => {});
    opts.changed();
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
    for (const map of [H.videos, H.cams]) {
      for (const [uid, v] of map) {
        if (!uids.has(uid)) {
          v.srcObject = null;
          v.remove();
          map.delete(uid);
        }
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
    if (H.screen) for (const t of H.screen.getTracks()) t.stop();
    H.screen = null;
    if (H.camera) for (const t of H.camera.getTracks()) t.stop();
    H.camera = null;
    H.selfView = null;
    H.videoMid = null;
    H.cameraMid = null;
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

  return { H, join, leave, leaveOnUnload, toggleMute, toggleScreen, canShare, toggleCamera, canCamera, onOffer, onIce, onLeft, resync, keepOnly };
}
