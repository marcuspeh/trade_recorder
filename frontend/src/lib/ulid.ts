// Minimal ULID generator (https://github.com/ulid/spec) with no external
// dependency. A ULID is 26 Crockford base32 characters: 10 characters of
// 48-bit millisecond timestamp followed by 16 characters (80 bits) of
// randomness. Generated keys are monotonic within the same millisecond (the
// random component is incremented), so repeated calls sort in creation order
// and never collide.

export const ULID_LENGTH = 26;

const ENCODING = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";
const TIME_LENGTH = 10;
const RANDOM_LENGTH = 16;
const RANDOM_BYTES = 10; // 80 bits

let lastTime = -1;
let lastRandom: Uint8Array | null = null;

function encodeTime(time: number): string {
  let out = "";
  let remaining = Math.floor(time);
  for (let i = 0; i < TIME_LENGTH; i++) {
    out = ENCODING[remaining % 32] + out;
    remaining = Math.floor(remaining / 32);
  }
  return out;
}

function encodeRandom(bytes: Uint8Array): string {
  let out = "";
  let buffer = 0;
  let bits = 0;
  for (const byte of bytes) {
    buffer = (buffer << 8) | byte;
    bits += 8;
    while (bits >= 5) {
      bits -= 5;
      out += ENCODING[(buffer >>> bits) & 31];
    }
  }
  return out;
}

function newRandom(): Uint8Array {
  const bytes = new Uint8Array(RANDOM_BYTES);
  crypto.getRandomValues(bytes);
  return bytes;
}

// incrementRandom returns the 80-bit random component plus one, or null on
// overflow (all 0xff bytes).
function incrementRandom(bytes: Uint8Array): Uint8Array | null {
  const next = new Uint8Array(bytes);
  for (let i = next.length - 1; i >= 0; i--) {
    if (next[i] < 0xff) {
      next[i] += 1;
      return next;
    }
    next[i] = 0;
  }
  return null;
}

/**
 * Generate a 26-character Crockford base32 ULID. `now` defaults to
 * `Date.now()` and is exposed only for deterministic tests.
 */
export function ulid(now: number = Date.now()): string {
  let time = Math.floor(now);
  let random: Uint8Array;

  if (lastRandom !== null && time <= lastTime) {
    time = lastTime;
    const incremented = incrementRandom(lastRandom);
    if (incremented !== null) {
      random = incremented;
    } else {
      time = lastTime + 1;
      random = newRandom();
    }
  } else {
    random = newRandom();
  }

  lastTime = time;
  lastRandom = random;
  return encodeTime(time) + encodeRandom(random).slice(0, RANDOM_LENGTH);
}
