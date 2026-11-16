// Notification sounds, made with Web Audio (no sound files). Browsers only
// allow sound after the page was touched once, so the audio context starts
// on the first interaction. Of the tabs that may play sound, only one
// plays it for an event (Web Locks); tabs that are still silent do not
// take part, so they never swallow a sound.

const KEY = 'chat.sounds';
let ctx = null;

export function soundsOn() {
  try { return localStorage.getItem(KEY) !== 'off'; } catch { return true; }
}

export function setSounds(on) {
  try { localStorage.setItem(KEY, on ? 'on' : 'off'); } catch { /* private mode */ }
}

let unlocked = false; // the page was interacted with: sound is allowed

function audio() {
  if (!ctx) {
    const AC = globalThis.AudioContext || globalThis.webkitAudioContext;
    if (!AC) return null;
    ctx = new AC();
  }
  return ctx;
}

// ready resumes the audio (browsers suspend or "interrupt" it, e.g. in
// background tabs) and tells whether it runs.
async function ready() {
  const ac = audio();
  if (!ac) return null;
  if (ac.state !== 'running') {
    try {
      await Promise.race([ac.resume(), new Promise((r) => setTimeout(r, 500))]);
    } catch { /* not allowed */ }
  }
  return ac.state === 'running' ? ac : null;
}

// unlockSounds prepares the audio on every interaction with the page (the
// browser may have suspended it in between).
export function unlockSounds() {
  const go = () => {
    const ac = audio();
    if (ac && ac.state !== 'running') ac.resume().catch(() => {});
    unlocked = true;
  };
  for (const ev of ['pointerdown', 'keydown', 'touchend']) addEventListener(ev, go, { capture: true, passive: true });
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
  if (!soundsOn() || !SOUNDS[name] || !unlocked) return;
  const now = Date.now();
  if (name === 'message' && now - last < 350) return; // several at once: one sound
  last = now;
  const run = async () => {
    const ac = await ready();
    if (ac) SOUNDS[name](ac);
    return !!ac;
  };
  if (!navigator.locks) { run(); return; }
  // Held briefly, so that the other tabs skip the same event.
  navigator.locks.request('chat-sound-' + name, { ifAvailable: true }, async (lock) => {
    if (!lock) return;
    if (await run()) await new Promise((r) => setTimeout(r, 300));
  }).catch(() => run());
}
