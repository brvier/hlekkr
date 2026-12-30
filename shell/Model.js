// Pure functions of the panel: parsing the daemon's JSON (hlekkrctl --json)
// and turning it into what the bar and the panel show. No QML here, so that
// node can test it (tests/model.test.js).

// CLI is the only place the client's name appears in the plugin's code.
var CLI = "hlekkrctl"
// APP is the desktop application's (package hlekkr-desktop), opened for what
// the panel cannot show: the recovery sheet.
var APP = "hlekkr"

var GLYPHS = {
  ok: "󰓦",
  syncing: "󰁪",
  problem: "󰓧",
  offline: "󰓨",
  silent: "󰓨",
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
  cancel: "󰅖",
  manage: "󰒓",
  offered: "󰉍",
  unshare: "󰍴",
  sheet: "󰐪",
  giveUp: "󰜺"
}

function translator(tr) {
  return typeof tr === "function" ? tr : function(key, fallback) { return fallback !== undefined ? fallback : key }
}

function formatter(fmt) {
  return typeof fmt === "function" ? fmt : function(v, d) { return d === undefined ? String(v) : Number(v).toFixed(d) }
}

// fill puts values in the %1, %2... of a text, in one pass: a name that looks
// like a placeholder stays a name.
function fill(text) {
  var values = arguments
  return String(text).replace(/%([1-9])/g, function(all, n) { return n < values.length ? String(values[n]) : all })
}

// clean makes a text that comes from another device fit to be shown in a
// line: without what breaks the line or reorders it, as the terminal
// interface does.
function clean(text) {
  return String(text === undefined || text === null ? "" : text).replace(/[\n\r\t]+/g, " ")
    .replace(/[\u0000-\u001f\u007f-\u009f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, "?")
}

// unmarked is a name for a control that guesses the format of its text, as the
// hint of a field does: nothing in it can be taken for markup.
function unmarked(name) {
  return clean(name).replace(/</g, "‹")
}

function list(value) {
  return Array.isArray(value) ? value : []
}

// byId finds a folder, a device or an offered folder; null without it.
function byId(items, id) {
  for (var i = 0; i < (items || []).length; i++)
    if (items[i].id === id) return items[i]
  return null
}

// cli builds a command line; socket is optional (empty: the default one).
function cli(socket, args, json) {
  var cmd = [CLI]
  if (socket) cmd.push("--socket", String(socket))
  if (json) cmd.push("--json")
  return cmd.concat(args)
}

// app is the desktop application's command line for one of its views.
function app(socket, view) {
  var cmd = [APP]
  if (socket) cmd.push("--socket", String(socket))
  return cmd.concat(["--view", view])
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
    o.status.name = clean(o.status.name)
    o.status.problems = list(o.status.problems)
    o.status.offered = list(o.status.offered)
    o.folders = list(o.folders)
    o.devices = list(o.devices)
    // The names are only shown: everything is asked by identifier. A file's
    // name, which identifies it, is left as it is (problemWhere).
    o.status.problems.forEach(function(p) {
      p.message = clean(p.message)
      p.sourceName = clean(p.sourceName)
    })
    o.status.offered.forEach(function(f) { f.label = clean(f.label) })
    // The daemon knows little of a folder it could not open.
    o.folders.forEach(function(f) {
      f.label = clean(f.label)
      f.devices = list(f.devices)
      f.conflicts = list(f.conflicts)
      f.originalsGone = list(f.originalsGone)
      f.errors = list(f.errors)
    })
    o.devices.forEach(function(d) {
      d.name = clean(d.name)
      d.problem = clean(d.problem)
      if (d.seenVia) d.seenVia.name = clean(d.seenVia.name)
    })
    return { ok: true, overview: o }
  } catch (e) {
    return { ok: false, overview: emptyOverview() }
  }
}

// restarted tells, from two overviews in a row, that the daemon has started
// again since a moment (in milliseconds): what it only kept in its memory then
// is gone. The date alone would not do: a clock that was set back makes a
// daemon that has not moved look younger than it is.
function restarted(before, now, since) {
  var started = now.status.started
  return started !== before.status.started && Date.parse(started) > since
}

// barState is one of offline, silent (the daemon is there and does not
// answer), problem, syncing, ok.
function barState(overview, online, silent) {
  if (!online || !overview || !overview.status) return silent ? "silent" : "offline"
  if (overview.status.problems.length > 0) return "problem"
  if (overview.status.state === "syncing") return "syncing"
  return "ok"
}

function barGlyph(state) {
  return GLYPHS[state] || GLYPHS.offline
}

// weight is how many problems an entry stands for. The daemon cuts its long
// lists too: an entry that has no name then stands for the others (more).
function weight(p) {
  return p.more > 1 ? p.more : 1
}

function problemCount(overview) {
  var count = 0
  if (overview && overview.status) overview.status.problems.forEach(function(p) { count += weight(p) })
  return count
}

function hasErrors(overview) {
  if (!overview || !overview.status) return false
  for (var i = 0; i < overview.status.problems.length; i++)
    if (overview.status.problems[i].level === "error") return true
  return false
}

function deviceTitle(d) {
  return d.name || shortId(d.id)
}

function deviceName(id, devices) {
  var d = byId(devices, id)
  return d ? deviceTitle(d) : shortId(id)
}

function shortId(id) {
  return String(id || "").substring(0, 7)
}

function problemTitle(p, tr) {
  return translator(tr)("problem." + p.kind, p.kind)
}

// PROBLEMS_SHOWN: how many problems of one sort a list shows. Thousands of
// files can have the same one, and a list is made anew at each change.
var PROBLEMS_SHOWN = 20

// shownProblems keeps the first problems of each sort (same device, folder
// and kind), so that no sort hides another. An entry after them says how many
// are left out (more), and nothing else: it has no name and no action.
function shownProblems(problems, limit) {
  var most = limit || PROBLEMS_SHOWN
  var total = {}
  var seen = {}
  var out = []
  function sort(p) { return [p.source || "", p.folder || "", p.kind].join("\n") }
  problems.forEach(function(p) { total[sort(p)] = (total[sort(p)] || 0) + weight(p) })
  problems.forEach(function(p) {
    var key = sort(p)
    seen[key] = (seen[key] || 0) + 1
    // Not for one: its own line takes no more room.
    if (seen[key] <= most || total[key] === most + 1) out.push(p)
    else if (seen[key] === most + 1)
      out.push({ level: p.level, kind: p.kind, folder: p.folder, source: p.source, sourceName: p.sourceName, more: total[key] - most })
  })
  return out
}

// firstOf does the same for the files of one folder: { shown, more }.
function firstOf(files, limit) {
  var most = limit || PROBLEMS_SHOWN
  var shown = files.length <= most + 1 ? files : files.slice(0, most)
  return { shown: shown, more: files.length - shown.length }
}

// moreText: "and 12 more", after a list that was shortened.
function moreText(more, tr, fmt) {
  return fill(translator(tr)("problem.more", "and %1 more"), formatter(fmt)(more))
}

// problemWhere names what the problem is about: a file, a folder or a device.
function problemWhere(p, devices) {
  if (p.name) return (p.folder ? p.folder + "/" : "") + clean(p.name)
  if (p.folder) return p.folder
  if (p.device) return deviceName(p.device, devices)
  return ""
}

// problemHeading: the device that reported the problem when it is not this
// one, the problem's title, and what it is about.
function problemHeading(p, devices, tr, fmt) {
  var parts = [problemTitle(p, tr), problemWhere(p, devices)]
  if (p.source) parts.unshift(p.sourceName || shortId(p.source))
  if (p.more) parts.push(moreText(p.more, tr, fmt))
  return parts.filter(function(part) { return part !== "" }).join(" · ")
}

// problemMeta: the message, and for another device's problem when its list
// was made. What a missing recovery sheet costs (SPEC.md section 14), or that a
// conflict leaves nothing to choose, comes before the message, which does not
// say it.
function problemMeta(p, nowMs, tr, fmt) {
  if (p.more) return ""
  var t = translator(tr)
  var parts = [p.message || ""]
  if (p.kind === "no-recovery-sheet") parts.unshift(t("sheet.without", "Without a sheet, the copy kept by an untrusted node is lost with your devices."))
  if (p.originalGone) parts.unshift(t("conflict.alone", "The file was deleted since: only this copy is left of it."))
  if (p.source) parts.push(fill(t("problem.reported", "reported %1"), relativeTime(p.reported, nowMs, tr, fmt)))
  return parts.filter(function(part) { return part !== "" }).join(" · ")
}

// deletionsArgs: applying the deletions that wait, no more than the count the
// person was shown.
function deletionsArgs(folderId, count) {
  return ["confirm-deletions", folderId, "--count", String(count)]
}

// giveUpArgs: waiting no more for the node of a restoration that a problem
// names.
function giveUpArgs(p) {
  return ["dismiss", p.kind, "--device", p.device]
}

// resolveArgs: the name comes last, after "--": it may begin with a dash.
function resolveArgs(folderId, name, keep) {
  return ["resolve", folderId, "--keep", keep, "--", String(name)]
}

// conflictChoices lists what can be kept of a conflict. Of a file that does not
// exist any more (gone), the copy is the only version left.
function conflictChoices(gone) {
  var copy = { id: "conflict", glyph: GLYPHS.keepConflict, tip: "action.keepConflict" }
  if (gone) return [copy]
  return [
    { id: "original", glyph: GLYPHS.keepOriginal, tip: "action.keepOriginal" },
    copy,
    { id: "both", glyph: GLYPHS.keepBoth, tip: "action.keepBoth" }
  ]
}

// problemActions lists the commands that resolve a problem, each with the
// hlekkrctl arguments, a glyph and a tooltip key. Another device's problem
// offers dismiss only (the daemon keeps no other action for it). Three have no
// arguments, as there is more to do than run them: deletions are applied
// after a question that says how many they are (deletionsArgs), a node is
// given up after one that says what is lost with it (giveUpArgs), and the
// recovery sheet is shown by a view (view), to be printed, as running the
// command would create one nobody sees.
function problemActions(p) {
  var out = []
  switch (p.action) {
  case "confirm-deletions":
    out.push({ id: "confirm", args: null, glyph: GLYPHS.confirm, tip: "action.confirmDeletions" })
    break
  case "rescan":
    out.push({ id: "rescan", args: ["rescan", p.folder], glyph: GLYPHS.rescan, tip: "action.rescan" })
    break
  case "rotate-key":
    out.push({ id: "rotate", args: ["rotate-key", p.folder], glyph: GLYPHS.key, tip: "action.rotateKey" })
    break
  case "resolve-conflict":
    out = conflictChoices(p.originalGone).map(function(c) {
      return { id: c.id, args: resolveArgs(p.folder, p.name, c.id), glyph: c.glyph, tip: c.tip }
    })
    break
  case "recovery-sheet":
    if (!p.source) out.push({ id: "sheet", args: null, view: "sheet", glyph: GLYPHS.sheet, tip: "action.recoverySheet" })
    break
  case "give-up-node":
    if (!p.source) out.push({ id: "giveUp", args: null, glyph: GLYPHS.giveUp, tip: "action.giveUpNode" })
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

// sheetLayout lays a recovery sheet's text out for printing and retyping,
// as the command-line client does (core/vault.SheetLayout): groups of six
// characters, eight groups per line, under the prefix.
function sheetLayout(text) {
  var s = String(text || "")
  var i = s.indexOf(":")
  if (i < 0) return s
  var lines = [s.slice(0, i + 1)]
  var body = s.slice(i + 1)
  var groups = []
  for (var j = 0; j < body.length; j += 6) groups.push(body.slice(j, j + 6))
  for (var k = 0; k < groups.length; k += 8) lines.push(groups.slice(k, k + 8).join(" "))
  return lines.join("\n")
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

// folderMeta: files, size, what remains to receive, and how many changes made
// in a receive-only folder stay there.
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
  var local = f.receiveOnlyChanges || 0
  if (local > 0) parts.push(t(local === 1 ? "folder.localChange" : "folder.localChanges", "%1 changes not sent").replace("%1", n(local)))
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
  // Seen through another device of the group (D64).
  else if (d.seenVia && d.seenVia.name)
    parts.push(fill(t("device.seenVia", "seen via %1 %2"), d.seenVia.name, relativeTime(d.seenVia.at, nowMs, tr, fmt)))
  else parts.push(t("device.lastSeen", "seen %1").replace("%1", relativeTime(d.lastSeen, nowMs, tr, fmt)))
  parts.push(d.trust === "untrusted" ? t("device.untrusted", "untrusted") : t("device.trusted", "trusted"))
  if (d.hub) parts.push(t("device.hub", "hub"))
  return parts.join(" · ")
}

// hereOnly tells why a device removed from this one stays in the group, "" if it
// leaves it. The group follows neither an untrusted node nor a device that it
// has removed, but against the one that removed it (docs/CRYPTO.md section 4).
function hereOnly(status, deviceId, tr) {
  var t = translator(tr)
  if (status.untrusted) return t("manager.hereOnly.node", "This computer is an untrusted node.")
  // Without a device, the notice is of a group that this one left for another.
  var by = status.problems.filter(function(p) { return p.kind === "self-revoked" && !p.source && p.device })
  if (by.length === 0 || by.some(function(p) { return p.device === deviceId })) return ""
  return t("manager.hereOnly.out", "This computer is no longer part of the group.")
}

// fileUrl is the address of a path, for the file manager. Each part is
// encoded: "#" and "?" would otherwise end the path.
function fileUrl(path) {
  return "file://" + String(path || "").split("/").map(encodeURIComponent).join("/")
}

// suggestedPath: the label comes from another device, so no separator and
// no leading dot (".." must not lead out of the home folder).
function suggestedPath(label, id) {
  var name = String(label || id || "").replace(/[\/\0]/g, "-").trim().replace(/^\.+/, "")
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

// ------------------------------------------------------------ management

// FOLDER_TYPES are the types a new folder can have, with their label keys.
var FOLDER_TYPES = ["sendreceive", "sendonly", "receiveonly"]

function contains(list, value) {
  return Array.isArray(list) && list.indexOf(value) !== -1
}

// folderDevices lists the devices a folder is shared with, each with what
// the daemon knows of it (null for a device no longer in the group).
function folderDevices(folder, devices) {
  return list(folder && folder.devices).map(function(id) { return { id: id, device: byId(devices, id) } })
}

// shareCandidates lists the known devices a folder is not shared with yet.
function shareCandidates(folder, devices) {
  var shared = folder && Array.isArray(folder.devices) ? folder.devices : []
  return (devices || []).filter(function(d) { return !contains(shared, d.id) })
}

// deviceFolders lists the folders shared with a device; with shared false,
// those it could be given (a vault, kept here for an untrusted node, is
// never shared further).
function deviceFolders(id, folders, shared) {
  return (folders || []).filter(function(f) {
    var has = contains(f.devices, id)
    return shared === false ? !has && f.type !== "vault" : has
  })
}

// labelFromPath: the last element of a path, the default name of a folder.
function labelFromPath(path) {
  var parts = String(path || "").trim().replace(/\/+$/, "").split("/")
  return parts[parts.length - 1] || ""
}

// newFolderId makes a folder ID from its name (config.ValidFolderID), with
// a random tail so that two devices creating "Documents" do not get the same
// folder by accident: a folder is shared, never matched by name.
function newFolderId(label, tail) {
  var base = String(label || "")
  base = base.normalize ? base.normalize("NFD").replace(/[̀-ͯ]/g, "") : base
  base = base.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").substring(0, 40) || "folder"
  var t = String(tail || "").toLowerCase().replace(/[^a-z0-9]/g, "").substring(0, 8)
  return t ? base + "-" + t : base
}

// randomTail: five characters for newFolderId.
function randomTail(random) {
  var r = typeof random === "function" ? random : Math.random
  var chars = "abcdefghijklmnopqrstuvwxyz0123456789"
  var out = ""
  for (var i = 0; i < 5; i++) out += chars.charAt(Math.floor(r() * chars.length) % chars.length)
  return out
}

// addFolderArgs: the hlekkrctl arguments that create a folder.
function addFolderArgs(path, label, type, deviceIds, tail) {
  var p = String(path || "").trim()
  var name = String(label || "").trim() || labelFromPath(p) || p
  var args = ["folder", "add", newFolderId(name, tail), "--label", name]
  if (contains(FOLDER_TYPES, type) && type !== "sendreceive") args.push("--type", type)
  for (var i = 0; i < (deviceIds || []).length; i++) args.push("--device", String(deviceIds[i]))
  return args.concat(["--", p])
}

// acceptArgs: keeping an offered folder here; its name and its devices come
// from the offer.
function acceptArgs(folderId, path) {
  return ["folder", "add", folderId, "--", String(path || "").trim()]
}

// grantArgs: the trust and folders given by a pairing code or an adoption.
function grantArgs(untrusted, folderIds) {
  var args = []
  if (untrusted) args.push("--trust", "untrusted")
  for (var i = 0; i < (folderIds || []).length; i++) args.push("--folder", String(folderIds[i]))
  return args
}

function pairArgs(untrusted, folderIds) {
  return ["pair"].concat(grantArgs(untrusted, folderIds))
}

// joinString gives the string that a device without a screen shows, out of the
// text someone pasted, or nothing when it is not one.
function joinString(text) {
  var s = String(text || "").trim()
  return /^[a-z][a-z0-9+.-]*:\/\/join\?\S+$/i.test(s) ? s : ""
}

// adoptArgs: adopting a device without a screen, whose string (joinString) is
// given on the standard input.
function adoptArgs(untrusted, folderIds) {
  return ["adopt", "-"].concat(grantArgs(untrusted, folderIds))
}

// folderName is what a folder is called, as deviceName is for a device.
function folderName(id, folders) {
  return folderTitle(byId(folders, id) || { id: id })
}

// named says what an action is about, for its outcome to be told once its view
// is gone: the action's label, then the folder and the device.
function named() {
  return Array.prototype.filter.call(arguments, function(part) { return !!part }).join(" · ")
}

// outage is the text for a command that failed without an answer of the daemon:
// "error.daemon" when it was not there, so that nothing was done, "error.silent"
// when it was and nobody knows. Empty for an answer, which errorText gives.
function outage(stderr) {
  var text = String(stderr || "").trim()
  if (text !== "" && !/^erreur : daemon not reachable on /m.test(text)) return ""
  return /: dial unix /.test(text) ? "error.daemon" : "error.silent"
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
    APP: APP,
    GLYPHS: GLYPHS,
    cli: cli,
    app: app,
    parseOverview: parseOverview,
    restarted: restarted,
    barState: barState,
    barGlyph: barGlyph,
    problemCount: problemCount,
    hasErrors: hasErrors,
    clean: clean,
    unmarked: unmarked,
    byId: byId,
    deviceTitle: deviceTitle,
    deviceName: deviceName,
    problemTitle: problemTitle,
    PROBLEMS_SHOWN: PROBLEMS_SHOWN,
    shownProblems: shownProblems,
    firstOf: firstOf,
    moreText: moreText,
    problemWhere: problemWhere,
    problemHeading: problemHeading,
    problemMeta: problemMeta,
    resolveArgs: resolveArgs,
    deletionsArgs: deletionsArgs,
    giveUpArgs: giveUpArgs,
    conflictChoices: conflictChoices,
    problemActions: problemActions,
    sheetLayout: sheetLayout,
    formatBytes: formatBytes,
    folderGlyph: folderGlyph,
    folderTitle: folderTitle,
    folderMeta: folderMeta,
    relativeTime: relativeTime,
    deviceMeta: deviceMeta,
    hereOnly: hereOnly,
    fileUrl: fileUrl,
    suggestedPath: suggestedPath,
    parseOffer: parseOffer,
    remainingSeconds: remainingSeconds,
    formatCountdown: formatCountdown,
    FOLDER_TYPES: FOLDER_TYPES,
    folderDevices: folderDevices,
    shareCandidates: shareCandidates,
    deviceFolders: deviceFolders,
    labelFromPath: labelFromPath,
    newFolderId: newFolderId,
    randomTail: randomTail,
    addFolderArgs: addFolderArgs,
    acceptArgs: acceptArgs,
    pairArgs: pairArgs,
    joinString: joinString,
    adoptArgs: adoptArgs,
    folderName: folderName,
    named: named,
    outage: outage,
    errorText: errorText
  }
}
