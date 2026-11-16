// Notification sounds, made with Web Audio (no sound files). Only one tab
// plays a sound for an event (Web Locks), and browsers only allow sound
// after the page was touched once, so the audio context starts on the
// first interaction.

const KEY = 'chat.sounds';
let ctx = null;

export function soundsOn() {
  try { return localStorage.getItem(KEY) !== 'off'; } catch { return true; }
}

export function setSounds(on) {
  try { localStorage.setItem(KEY, on ? 'on' : 'off'); } catch { /* private mode */ }
}

function audio() {
  if (!ctx) {
    const AC = globalThis.AudioContext || globalThis.webkitAudioContext;
    if (!AC) return null;
    ctx = new AC();
  }
  if (ctx.state === 'suspended') ctx.resume().catch(() => {});
  return ctx;
}

// unlock prepares the audio on the first interaction with the page.
export function unlockSounds() {
  const go = () => {
    audio();
    for (const ev of ['pointerdown', 'keydown']) removeEventListener(ev, go, true);
  };
  for (const ev of ['pointerdown', 'keydown']) addEventListener(ev, go, true);
}

// tone plays a soft sine note: frequency, start offset and length in seconds.
function tone(ac, freq, at, len, gain = 0.18) {
  const t = ac.currentTime + at;
  const osc = ac.createOscillator();
  const g = ac.createGain();
  osc.type = 'sine';
  osc.frequency.setValueAtTime(freq, t);
  g.gain.setValueAtTime(0, t);
  g.gain.linearRampToValueAtTime(gain, t + 0.012);
  g.gain.exponentialRampToValueAtTime(0.0001, t + len);
  osc.connect(g).connect(ac.destination);
  osc.start(t);
  osc.stop(t + len + 0.05);
}

const SOUNDS = {
  // two quick notes, up a fourth
  message: (ac) => { tone(ac, 880, 0, 0.18); tone(ac, 1174.7, 0.09, 0.3); },
  // a rising chord, a little longer: someone is calling
  huddle: (ac) => {
    tone(ac, 523.3, 0, 0.5, 0.14); tone(ac, 659.3, 0.12, 0.5, 0.14);
    tone(ac, 784, 0.24, 0.55, 0.14); tone(ac, 1046.5, 0.36, 0.8, 0.16);
  },
};

let last = 0;

/** play a sound ("message" or "huddle") in just one of the open tabs. */
export function play(name) {
  if (!soundsOn() || !SOUNDS[name]) return;
  const now = Date.now();
  if (name === 'message' && now - last < 700) return; // a burst of messages: one sound
  last = now;
  const run = () => {
    const ac = audio();
    if (ac && ac.state === 'running') SOUNDS[name](ac);
  };
  if (navigator.locks) {
    // The lock is kept a moment, so other tabs skip the same event.
    navigator.locks.request('chat-sound-' + name, { ifAvailable: true }, (lock) => {
      if (!lock) return;
      run();
      return new Promise((r) => setTimeout(r, 1200));
    }).catch(run);
  } else {
    run();
  }
}
