// Password hashing (scrypt + per-user random salt) and in-memory sessions.
import crypto from "node:crypto";
import { promisify } from "node:util";

const scrypt = promisify(crypto.scrypt);
const KEY_LEN = 64;
const SCRYPT_OPTS = { N: 16384, r: 8, p: 1, maxmem: 64 * 1024 * 1024 };

export async function hashPassword(password) {
  const salt = crypto.randomBytes(16);
  const hash = await scrypt(password.normalize("NFKC"), salt, KEY_LEN, SCRYPT_OPTS);
  return `scrypt$${SCRYPT_OPTS.N}$${salt.toString("base64")}$${hash.toString("base64")}`;
}

export async function verifyPassword(password, stored) {
  const parts = String(stored || "").split("$");
  if (parts.length !== 4 || parts[0] !== "scrypt") return false;
  const N = Number(parts[1]);
  const salt = Buffer.from(parts[2], "base64");
  const expected = Buffer.from(parts[3], "base64");
  const actual = await scrypt(password.normalize("NFKC"), salt, expected.length, { ...SCRYPT_OPTS, N });
  return crypto.timingSafeEqual(actual, expected);
}

/** A dummy hash so a login for an unknown email costs the same time as a real one. */
export const DUMMY_HASH = await hashPassword(crypto.randomBytes(16).toString("hex"));

export class Sessions {
  constructor(ttlMs = 24 * 60 * 60 * 1000) {
    this.ttlMs = ttlMs;
    this.map = new Map();
    setInterval(() => this.sweep(), 10 * 60 * 1000).unref();
  }

  create(userId) {
    const token = crypto.randomBytes(32).toString("base64url");
    this.map.set(token, { userId, expires: Date.now() + this.ttlMs });
    return token;
  }

  get(token) {
    if (!token) return null;
    const s = this.map.get(token);
    if (!s) return null;
    if (s.expires < Date.now()) {
      this.map.delete(token);
      return null;
    }
    return s;
  }

  destroy(token) {
    this.map.delete(token);
  }

  destroyUser(userId) {
    for (const [t, s] of this.map) if (s.userId === userId) this.map.delete(t);
  }

  sweep() {
    const now = Date.now();
    for (const [t, s] of this.map) if (s.expires < now) this.map.delete(t);
  }
}
