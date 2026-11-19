// Tiny JSON-file store for this demo app's OWN data: its users (with password
// hashes), the device ids NotifyKit returned, and which notifications each
// user sent. NotifyKit keeps its own data; this app never touches its database.
import fs from "node:fs";
import path from "node:path";

export class Store {
  constructor(file) {
    this.file = file;
    fs.mkdirSync(path.dirname(file), { recursive: true });
    this.data = { users: [], devices: [], sent: [] };
    if (fs.existsSync(file)) {
      this.data = { ...this.data, ...JSON.parse(fs.readFileSync(file, "utf8")) };
    }
  }

  save() {
    const tmp = `${this.file}.tmp`;
    fs.writeFileSync(tmp, JSON.stringify(this.data, null, 2), { mode: 0o600 });
    fs.renameSync(tmp, this.file);
  }

  // users
  userByEmail(email) {
    return this.data.users.find((u) => u.email === email) || null;
  }
  userById(id) {
    return this.data.users.find((u) => u.id === id) || null;
  }
  addUser(user) {
    this.data.users.push(user);
    this.save();
  }
  updateUser(id, patch) {
    const u = this.userById(id);
    if (u) Object.assign(u, patch);
    this.save();
    return u;
  }
  deleteUser(id) {
    this.data.users = this.data.users.filter((u) => u.id !== id);
    this.data.devices = this.data.devices.filter((d) => d.userId !== id);
    this.data.sent = this.data.sent.filter((s) => s.userId !== id);
    this.save();
  }

  // devices (NotifyKit has no "list devices" route, so we remember the ids)
  devicesOf(userId) {
    return this.data.devices.filter((d) => d.userId === userId);
  }
  addDevice(device) {
    this.data.devices = this.data.devices.filter((d) => d.id !== device.id);
    this.data.devices.push(device);
    this.save();
  }
  removeDevice(userId, id) {
    this.data.devices = this.data.devices.filter((d) => !(d.userId === userId && d.id === id));
    this.save();
  }

  // notifications sent through this app, so users only see status of their own
  recordSent(entry) {
    if (this.data.sent.some((s) => s.notificationId === entry.notificationId)) return;
    this.data.sent.unshift(entry);
    this.data.sent = this.data.sent.slice(0, 2000);
    this.save();
  }
  sentBy(userId) {
    return this.data.sent.filter((s) => s.userId === userId);
  }
  sentEntry(notificationId) {
    return this.data.sent.find((s) => s.notificationId === notificationId) || null;
  }
}
