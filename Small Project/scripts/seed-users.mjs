// Seed test users into Small Project through its normal register route,
// so each user is password-hashed here AND synced to NotifyKit
// (PUT /api/v1/users/{id}) exactly like a real sign-up.
//
// Small Project must be running (npm start); then, in another terminal:
//   npm run seed                       (defaults below)
//   TOTAL=50 BASE_EMAIL=me DOMAIN=@example.com npm run seed
//
// Writes data/test_users.csv (gitignored). Safe to re-run: existing emails are skipped.
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const URL = (process.env.SP_URL || "http://localhost:3000") + "/app/register";
const PASSWORD = process.env.SEED_PASSWORD || "Vishal@123";
const BASE_EMAIL = process.env.BASE_EMAIL || "viahalyadav0987";
const DOMAIN = process.env.DOMAIN || "@gmail.com";
const TOTAL = Number(process.env.TOTAL || 1000);
const START = Number(process.env.START || 1);
const DELAY_MS = Number(process.env.DELAY_MS || 20);

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const csvRows = ["n,user_id,email,password,notifykit_sync"];
const counts = { created: 0, skipped: 0, syncFailed: 0, failed: 0 };

async function registerOne(i) {
  const email = `${BASE_EMAIL}+test${i}${DOMAIN}`;
  try {
    const res = await fetch(URL, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ email, name: `Test User ${i}`, password: PASSWORD }),
    });
    const out = await res.json().catch(() => ({}));
    if (res.ok) {
      const sync = out.data?.notifykit_sync;
      counts.created++;
      if (sync !== "ok") counts.syncFailed++;
      csvRows.push(`${i},${out.data.user.id},${email},${PASSWORD},${sync}`);
      console.log(`✅ ${i} ${email} -> ${out.data.user.id}${sync === "ok" ? "" : "  (NotifyKit sync FAILED: " + out.warning + ")"}`);
    } else if (out.error?.code === "EMAIL_TAKEN") {
      counts.skipped++;
      console.log(`↷ ${i} ${email} already exists`);
    } else {
      counts.failed++;
      console.log(`❌ ${i} ${email} -> ${res.status} ${out.error?.code}: ${out.error?.message}`);
    }
  } catch (err) {
    counts.failed++;
    console.log(`🔥 ${i} ${email} -> ${err.message} (is Small Project running at ${URL}?)`);
    return false;
  }
  return true;
}

console.log(`🚀 Registering users ${START}..${START + TOTAL - 1} at ${URL}`);
for (let i = START; i < START + TOTAL; i++) {
  if (!(await registerOne(i))) break;
  await sleep(DELAY_MS);
}

const csvPath = path.join(ROOT, "data", "test_users.csv");
fs.mkdirSync(path.dirname(csvPath), { recursive: true });
fs.writeFileSync(csvPath, csvRows.join("\n") + "\n", { mode: 0o600 });
console.log(`\n🎉 created ${counts.created}, already existed ${counts.skipped}, failed ${counts.failed}, NotifyKit sync failed ${counts.syncFailed}`);
console.log(`   CSV: ${csvPath}`);
