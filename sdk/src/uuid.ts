let last = 0;
let count = 0;

/**
 * A UUID version 7. They sort in the order they were made, also within a millisecond, so events keep
 * their order. crypto.randomUUID isn't used because it is missing on plain http.
 */
export function newId(): string {
  const now = Date.now();
  count = now === last ? count + 1 : 0;
  last = now;
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  for (let i = 5, rest = now; i >= 0; i--) {
    bytes[i] = rest % 256;
    rest = Math.floor(rest / 256);
  }
  bytes[6] = 0x70 | ((count >> 8) & 0x0f);
  bytes[7] = count;
  bytes[8] = 0x80 | (bytes[8] & 0x3f);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('').replace(/^(.{8})(.{4})(.{4})(.{4})/, '$1-$2-$3-$4-');
}

/** When newId() made it, in ms. */
export const madeAt = (uuid: string) => parseInt(uuid.replace('-', '').slice(0, 12), 16);
