// Pure functions of the panel: parsing the daemon's JSON (hlekkrctl --json)
// and turning it into what the bar and the panel show. No QML here, so that
// node can test it (tests/model.test.js).

// CLI is the only place the client's name appears in the plugin's code.
var CLI = "hlekkrctl"

var GLYPHS = {
  ok: "󰓦",
  syncing: "󰁪",
  problem: "󰓧",
  offline: "󰓨",
  folder: "󰉋",
  folderPaused: "󰏤",
  device: "󰌢",
  deviceOff: "󰛧",
  warning: "󰀦",
  error: "󰀧",
  confirm: "󰄬",
  rescan: "󰑐",
  key: "󰌋",
  dismiss: "󰅖",
  keepOriginal: "󰈔",
  keepConflict: "󰈙",
  keepBoth: "󰆏",
  pause: "󰏤",
  resume: "󰐊",
  open: "󰝰",
  add: "󰐕",
  pair: "󰐲",
  cancel: "󰅖"
}

function translator(tr) {
  return typeof tr === "function" ? tr : function(key, fallback) { return fallback !== undefined ? fallback : key }
}

function formatter(fmt) {
  return typeof fmt === "function" ? fmt : function(v, d) { return d === undefined ? String(v) : Number(v).toFixed(d) }
}

// cli builds a command line; socket is optional (empty: the default one).
function cli(socket, args, json) {
  var cmd = [CLI]
  if (socket) cmd.push("--socket", String(socket))
  if (json) cmd.push("--json")
  return cmd.concat(args)
}

function emptyOverview() {
  return { status: { state: "", problems: [], offered: [], name: "", deviceId: "" }, folders: [], devices: [] }
}

function parseOverview(raw) {
  var text = String(raw || "").trim()
  if (text === "") return { ok: false, overview: emptyOverview() }
  try {
    var o = JSON.parse(text)
    if (!o || typeof o !== "object" || !o.status) return { ok: false, overview: emptyOverview() }
    o.status.problems = Array.isArray(o.status.problems) ? o.status.problems : []
    o.status.offered = Array.isArray(o.status.offered) ? o.status.offered : []
    o.folders = Array.isArray(o.folders) ? o.folders : []
    o.devices = Array.isArray(o.devices) ? o.devices : []
    return { ok: true, overview: o }
  } catch (e) {
    return { ok: false, overview: emptyOverview() }
  }
}

// barState is one of offline, problem, syncing, ok.
function barState(overview, online) {
  if (!online || !overview || !overview.status) return "offline"
  if (overview.status.problems.length > 0) return "problem"
  if (overview.status.state === "syncing") return "syncing"
  return "ok"
}

function barGlyph(state) {
  return GLYPHS[state] || GLYPHS.offline
}

function problemCount(overview) {
  return overview && overview.status ? overview.status.problems.length : 0
}

function hasErrors(overview) {
  if (!overview || !overview.status) return false
  for (var i = 0; i < overview.status.problems.length; i++)
    if (overview.status.problems[i].level === "error") return true
  return false
}

function deviceName(id, devices) {
  for (var i = 0; i < (devices || []).length; i++)
    if (devices[i].id === id) return devices[i].name || shortId(id)
  return shortId(id)
}

function shortId(id) {
  return String(id || "").substring(0, 7)
}

function problemTitle(p, tr) {
  return translator(tr)("problem." + p.kind, p.kind)
}

// problemWhere names what the problem is about: a file, a folder or a device.
function problemWhere(p, devices) {
  if (p.name) return (p.folder ? p.folder + "/" : "") + p.name
  if (p.folder) return p.folder
  if (p.device) return deviceName(p.device, devices)
  return ""
}

// problemHeading: the device that reported the problem when it is not this
// one, the problem's title, and what it is about.
function problemHeading(p, devices, tr) {
  var where = problemWhere(p, devices)
  return (p.source ? (p.sourceName || shortId(p.source)) + " · " : "") +
    problemTitle(p, tr) + (where !== "" ? " — " + where : "")
}

// problemMeta: the message, and for another device's problem when its list
// was made.
function problemMeta(p, nowMs, tr, fmt) {
  var meta = p.message || ""
  if (p.source) {
    var when = translator(tr)("problem.reported", "reported %1").replace("%1", relativeTime(p.reported, nowMs, tr, fmt))
    meta = meta ? meta + " · " + when : when
  }
  return meta
}

// problemActions lists the commands that resolve a problem, each with the
// hlekkrctl arguments, a glyph and a tooltip key. Another device's problem
// offers dismiss only (the daemon keeps no other action for it).
function problemActions(p) {
  var out = []
  switch (p.action) {
  case "confirm-deletions":
    out.push({ id: "confirm", args: ["confirm-deletions", p.folder], glyph: GLYPHS.confirm, tip: "action.confirmDeletions" })
    break
  case "rescan":
    out.push({ id: "rescan", args: ["rescan", p.folder], glyph: GLYPHS.rescan, tip: "action.rescan" })
    break
  case "rotate-key":
    out.push({ id: "rotate", args: ["rotate-key", p.folder], glyph: GLYPHS.key, tip: "action.rotateKey" })
    break
  case "resolve-conflict":
    out.push({ id: "original", args: ["resolve", p.folder, p.name, "--keep", "original"], glyph: GLYPHS.keepOriginal, tip: "action.keepOriginal" })
    out.push({ id: "conflict", args: ["resolve", p.folder, p.name, "--keep", "conflict"], glyph: GLYPHS.keepConflict, tip: "action.keepConflict" })
    out.push({ id: "both", args: ["resolve", p.folder, p.name, "--keep", "both"], glyph: GLYPHS.keepBoth, tip: "action.keepBoth" })
    break
  case "dismiss":
    var args = ["dismiss", p.kind]
    if (p.folder) args.push("--folder", p.folder)
    if (p.device) args.push("--device", p.device)
    if (p.source) args.push("--source", p.source)
    out.push({ id: "dismiss", args: args, glyph: GLYPHS.dismiss, tip: "action.dismiss" })
    break
  }
  if (p.kind === "root-missing" && out.length === 0 && !p.source)
    out.push({ id: "rescan", args: ["rescan", p.folder], glyph: GLYPHS.rescan, tip: "action.rescan" })
  return out
}

function formatBytes(bytes, fmt, tr) {
  var f = formatter(fmt)
  var t = translator(tr)
  var value = Number(bytes || 0)
  if (!isFinite(value) || value <= 0) return f(0) + " " + t("unit.B", "B")
  var units = ["B", "KB", "MB", "GB", "TB"]
  var i = 0
  while (value >= 1000 && i < units.length - 1) {
    value = value / 1000
    i++
  }
  var decimals = value >= 100 || i === 0 ? 0 : (value >= 10 ? 1 : 2)
  return f(Number(value.toFixed(decimals))) + " " + t("unit." + units[i], units[i])
}

function folderGlyph(f) {
  return f.paused ? GLYPHS.folderPaused : GLYPHS.folder
}

function folderTitle(f) {
  return f.label || f.id
}

// folderMeta: files, size, and what remains to receive.
function folderMeta(f, tr, fmt) {
  var t = translator(tr)
  var n = formatter(fmt)
  var parts = []
  if (f.paused) parts.push(t("folder.paused", "paused"))
  else if (f.state === "error") parts.push(t("folder.error", "error"))
  else if (f.state === "scanning") parts.push(t("folder.scanning", "scanning"))
  else if ((f.needFiles || 0) + (f.needDeletions || 0) > 0)
    parts.push(t("folder.toReceive", "%1 to receive").replace("%1", n((f.needFiles || 0) + (f.needDeletions || 0))))
  else parts.push(t("folder.upToDate", "up to date"))
  if (f.type === "vault") parts.push(t("folder.vault", "encrypted vault"))
  parts.push(t("folder.files", "%1 files").replace("%1", n(f.localFiles || 0)))
  parts.push(formatBytes(f.localBytes, fmt, tr))
  return parts.join(" · ")
}

function parseTime(iso) {
  if (!iso) return 0
  var ms = Date.parse(iso)
  return isFinite(ms) && ms > 0 ? ms : 0
}

function relativeTime(iso, nowMs, tr, fmt) {
  var t = translator(tr)
  var f = formatter(fmt)
  var ms = parseTime(iso)
  if (ms === 0) return t("time.never", "never")
  var now = nowMs === undefined || nowMs === null ? Date.now() : Number(nowMs)
  var diff = Math.max(0, Math.floor((now - ms) / 1000))
  if (diff < 60) return t("time.justNow", "just now")
  var minutes = Math.floor(diff / 60)
  if (minutes < 60) return t("time.minutesAgo", "%1 min ago").replace("%1", f(minutes))
  var hours = Math.floor(minutes / 60)
  if (hours < 24) return t("time.hoursAgo", "%1 h ago").replace("%1", f(hours))
  return t("time.daysAgo", "%1 d ago").replace("%1", f(Math.floor(hours / 24)))
}

function deviceMeta(d, nowMs, tr, fmt) {
  var t = translator(tr)
  var parts = []
  if (d.connected) parts.push(t("device.connected", "connected"))
  else parts.push(t("device.lastSeen", "seen %1").replace("%1", relativeTime(d.lastSeen, nowMs, tr, fmt)))
  parts.push(d.trust === "untrusted" ? t("device.untrusted", "untrusted") : t("device.trusted", "trusted"))
  if (d.hub) parts.push(t("device.hub", "hub"))
  return parts.join(" · ")
}

// folderIdFromPath proposes a valid folder ID (config.ValidFolderID) from a
// path's last element.
function folderIdFromPath(path) {
  var parts = String(path || "").replace(/\/+$/, "").split("/")
  var base = parts[parts.length - 1] || ""
  var id = base.normalize ? base.normalize("NFD").replace(/[̀-ͯ]/g, "") : base
  id = id.toLowerCase().replace(/[^a-z0-9._-]+/g, "-").replace(/^[^a-z0-9]+/, "").substring(0, 64)
  return id || "folder"
}

function suggestedPath(label, id) {
  var name = String(label || id || "").replace(/[\/\0]/g, "-").trim()
  return "~/" + (name || "Sync")
}

// parseOffer reads `hlekkrctl --json pair`. A malformed QR matrix gives an
// empty one rather than a code that cannot scan.
function parseOffer(raw) {
  var empty = { ok: false, payload: "", expires: "", size: 0, rows: [] }
  try {
    var o = JSON.parse(String(raw || ""))
    if (!o || typeof o.payload !== "string" || !o.qr) return empty
    var rows = Array.isArray(o.qr.rows) ? o.qr.rows : []
    var size = Number(o.qr.size || 0)
    if (size === 0 || rows.length !== size) return empty
    for (var i = 0; i < rows.length; i++)
      if (typeof rows[i] !== "string" || rows[i].length !== size || !/^[01]+$/.test(rows[i])) return empty
    return { ok: true, payload: o.payload, expires: String(o.expires || ""), size: size, rows: rows }
  } catch (e) {
    return empty
  }
}

function remainingSeconds(expiresIso, nowMs) {
  var ms = parseTime(expiresIso)
  if (ms === 0) return 0
  var now = nowMs === undefined || nowMs === null ? Date.now() : Number(nowMs)
  return Math.max(0, Math.floor((ms - now) / 1000))
}

function formatCountdown(seconds) {
  var s = Math.max(0, Math.floor(seconds))
  var m = Math.floor(s / 60)
  var r = s % 60
  return m + ":" + (r < 10 ? "0" : "") + r
}

// errorText keeps the useful line of a failed command ("erreur : ...").
function errorText(stderr, stdout) {
  var text = String(stderr || stdout || "").trim().split(/\r?\n/).filter(function(l) { return l !== "" })
  var line = text.length > 0 ? text[text.length - 1] : ""
  line = line.replace(/^erreur : /, "")
  return line.length > 160 ? line.substring(0, 157) + "…" : line
}

if (typeof module !== "undefined") {
  module.exports = {
    CLI: CLI,
    GLYPHS: GLYPHS,
    cli: cli,
    parseOverview: parseOverview,
    barState: barState,
    barGlyph: barGlyph,
    problemCount: problemCount,
    hasErrors: hasErrors,
    deviceName: deviceName,
    problemTitle: problemTitle,
    problemWhere: problemWhere,
    problemHeading: problemHeading,
    problemMeta: problemMeta,
    problemActions: problemActions,
    formatBytes: formatBytes,
    folderGlyph: folderGlyph,
    folderTitle: folderTitle,
    folderMeta: folderMeta,
    relativeTime: relativeTime,
    deviceMeta: deviceMeta,
    folderIdFromPath: folderIdFromPath,
    suggestedPath: suggestedPath,
    parseOffer: parseOffer,
    remainingSeconds: remainingSeconds,
    formatCountdown: formatCountdown,
    errorText: errorText
  }
}
