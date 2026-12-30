// Run with: node --test shell/tests/
const test = require("node:test")
const assert = require("node:assert/strict")
const path = require("node:path")
const fs = require("node:fs")
const Model = require("../Model.js")

const fr = JSON.parse(fs.readFileSync(path.join(__dirname, "..", "i18n", "fr.json"), "utf8"))
const en = JSON.parse(fs.readFileSync(path.join(__dirname, "..", "i18n", "en.json"), "utf8"))
const t = (key, fallback) => (typeof fr[key] === "string" ? fr[key] : fallback !== undefined ? fallback : key)

const overview = {
  status: {
    state: "warning", name: "portable", deviceId: "AAAA-BBBB",
    problems: [
      { level: "warning", kind: "conflict", folder: "docs", name: "a.conflict-20261203-101010-ABCDEFG.txt", message: "conflict copy", action: "resolve-conflict" },
      { level: "error", kind: "root-missing", folder: "photos", message: "folder root missing" },
      { level: "warning", kind: "stale-device", device: "PI1234567", message: "not seen" },
      { level: "warning", kind: "untrusted-statement", device: "VPS7654321", message: "ignored", action: "dismiss" }
    ],
    offered: [{ id: "music", label: "Musique", device: "PI1234567" }]
  },
  folders: [{ id: "docs", label: "Documents", localFiles: 12, localBytes: 3400000, needFiles: 2, needDeletions: 1, state: "idle" }],
  devices: [{ id: "PI1234567", name: "pi", connected: false, lastSeen: "2026-12-01T10:00:00Z", trust: "trusted", hub: true }]
}

test("catalogs have the same keys and cover every problem kind of the daemon", () => {
  assert.deepEqual(Object.keys(fr).sort(), Object.keys(en).sort())
  const goLabels = fs.readFileSync(path.join(__dirname, "..", "..", "internal", "fr", "fr.go"), "utf8")
  const kinds = [...goLabels.split("var Problem")[1].split("}")[0].matchAll(/"([a-z-]+)":/g)].map(m => m[1])
  assert.ok(kinds.length >= 12)
  for (const k of kinds) assert.ok(fr["problem." + k], "missing problem." + k)
})

test("no function is defined twice", () => {
  // The last one wins, without a word.
  for (const file of ["../Model.js", "../../desktop/src/Requests.js"]) {
    const names = [...fs.readFileSync(path.join(__dirname, file), "utf8").matchAll(/^function (\w+)/gm)].map(m => m[1])
    assert.ok(names.length > 10, file)
    assert.deepEqual(names.filter((name, i) => names.indexOf(name) !== i), [], file)
  }
})

test("a daemon that has started again is told from one whose clock was set back", () => {
  const started = time => ({ status: { started: time } })
  const [a, b] = ["2026-01-01T10:00:00.123456789+01:00", "2026-01-01T10:05:00.987654321+01:00"].map(started)
  const between = Date.parse("2026-01-01T09:03:00Z"), after = Date.parse("2026-01-01T09:06:00Z")
  assert.equal(Model.restarted(a, b, between), true)
  assert.equal(Model.restarted(a, b, after), false)
  assert.equal(Model.restarted(b, b, between), false)
  assert.equal(Model.restarted(a, started(undefined), between), false)
})

test("parseOverview accepts the daemon's JSON and rejects garbage", () => {
  const r = Model.parseOverview(JSON.stringify(overview))
  assert.equal(r.ok, true)
  assert.equal(r.overview.folders.length, 1)
  assert.equal(Model.parseOverview("").ok, false)
  assert.equal(Model.parseOverview("{nope").ok, false)
  const sparse = Model.parseOverview('{"status":{"state":"ok"}}')
  assert.equal(sparse.ok, true)
  assert.deepEqual(sparse.overview.status.problems, [])
  assert.deepEqual(sparse.overview.devices, [])
  // The daemon knows little of a folder it could not open.
  const bare = Model.parseOverview('{"status":{"state":"warning"},"folders":[{"id":"docs","devices":null}]}').overview.folders[0]
  assert.deepEqual([bare.devices, bare.conflicts, bare.errors], [[], [], []])
})

test("names and messages from other devices stay in their line", () => {
  assert.equal(Model.clean("a\nb\t c"), "a b  c")
  assert.equal(Model.clean("facture\u202Efdp.exe \u0007"), "facture?fdp.exe ?")
  assert.equal(Model.clean("Été, 日本語, <b>50 %1</b>"), "Été, 日本語, <b>50 %1</b>")
  assert.equal(Model.clean(undefined), "")
  assert.equal(Model.unmarked("<b>Photos</b>\n"), "‹b>Photos‹/b> ")
  const o = Model.parseOverview(JSON.stringify({
    status: {
      name: "a\nb", offered: [{ id: "x", label: "a\nb" }],
      problems: [{ kind: "conflict", folder: "docs", name: "a\nb", message: "a\nb", sourceName: "a\nb" }]
    },
    folders: [{ id: "docs", label: "a\nb", path: "/a\nb" }],
    devices: [{ id: "D", name: "a\nb", seenVia: { name: "a\nb" } }]
  })).overview
  const problem = o.status.problems[0]
  for (const text of [o.status.name, o.status.offered[0].label, problem.message, problem.sourceName,
    Model.problemWhere({ name: problem.name }, []), o.folders[0].label, o.devices[0].name, o.devices[0].seenVia.name])
    assert.equal(text, "a b")
  // What names a file to the daemon is left alone.
  assert.equal(problem.name, "a\nb")
  assert.equal(o.folders[0].path, "/a\nb")
})

test("a name that looks like a placeholder is only a name", () => {
  const via = { trust: "trusted", seenVia: { at: "2026-12-01T12:50:00Z", device: "X", name: "$& %2 %1" } }
  assert.equal(Model.deviceMeta(via, Date.parse("2026-12-01T13:00:00Z"), t), "vu via $& %2 %1 il y a 10 min · de confiance")
})

test("bar state: offline, problem, syncing, ok", () => {
  const o = Model.parseOverview(JSON.stringify(overview)).overview
  assert.equal(Model.barState(o, false), "offline")
  assert.equal(Model.barState(o, true), "problem")
  assert.equal(Model.problemCount(o), 4)
  assert.equal(Model.hasErrors(o), true)
  const syncing = { status: { state: "syncing", problems: [] } }
  assert.equal(Model.barState(syncing, true), "syncing")
  assert.equal(Model.barState({ status: { state: "ok", problems: [] } }, true), "ok")
  assert.notEqual(Model.barGlyph("ok"), Model.barGlyph("problem"))
  assert.equal(Model.barGlyph("unknown"), Model.barGlyph("offline"))
  // A daemon that is there and does not answer is not one that is stopped.
  assert.equal(Model.barState(o, false, true), "silent")
  for (const state of ["ok", "syncing", "problem", "offline", "silent"])
    assert.ok(fr["state." + state] && en["state." + state], "missing state." + state)
})

test("problem actions map to hlekkrctl commands", () => {
  const [conflict, root, stale, untrusted] = overview.status.problems
  const ids = Model.problemActions(conflict).map(a => a.args)
  assert.deepEqual(ids, [
    ["resolve", "docs", "--keep", "original", "--", conflict.name],
    ["resolve", "docs", "--keep", "conflict", "--", conflict.name],
    ["resolve", "docs", "--keep", "both", "--", conflict.name]
  ])
  assert.deepEqual(Model.problemActions(root).map(a => a.args), [["rescan", "photos"]])
  assert.deepEqual(Model.problemActions(stale), [])
  assert.deepEqual(Model.problemActions(untrusted)[0].args, ["dismiss", "untrusted-statement", "--device", "VPS7654321"])
  // Deletions are applied after a question, with the number it gave.
  const deletions = Model.problemActions({ action: "confirm-deletions", folder: "docs" })
  assert.deepEqual(deletions.map(a => [a.id, a.args]), [["confirm", null]])
  assert.deepEqual(Model.deletionsArgs("docs", 12), ["confirm-deletions", "docs", "--count", "12"])
  assert.deepEqual(Model.problemActions({ action: "rotate-key", folder: "docs" })[0].args, ["rotate-key", "docs"])
  // The sheet is shown by a view, never created blind by the command; not
  // from a warning another device reported.
  const sheet = Model.problemActions({ kind: "no-recovery-sheet", action: "recovery-sheet", folder: "docs" })
  assert.deepEqual(sheet.map(a => [a.id, a.args, a.view]), [["sheet", null, "sheet"]])
  assert.ok(fr[sheet[0].tip] && en[sheet[0].tip], "missing " + sheet[0].tip)
  assert.deepEqual(Model.problemActions({ kind: "no-recovery-sheet", action: "recovery-sheet", source: "X13" }), [])
  assert.deepEqual(Model.app("", "sheet"), [Model.APP, "--view", "sheet"])
  assert.deepEqual(Model.app("/run/s.sock", "sheet"), [Model.APP, "--socket", "/run/s.sock", "--view", "sheet"])
  for (const p of overview.status.problems)
    for (const a of Model.problemActions(p)) assert.ok(fr[a.tip], "missing " + a.tip)
})

test("of a file that was deleted since, only its conflict copy can be kept", () => {
  const p = { ...overview.status.problems[0], originalGone: true }
  assert.deepEqual(Model.problemActions(p).map(a => a.args), [["resolve", "docs", "--keep", "conflict", "--", p.name]])
  assert.equal(Model.problemMeta(p, 0, t), fr["conflict.alone"] + " · conflict copy")
  assert.match(fr["conflict.alone"], /supprimé.*que cette copie/)
  assert.match(en["conflict.alone"], /deleted.*only this copy/)
  // The state of a folder says it of its own list; a daemon of version 0.14.4
  // does not.
  const folders = [{ id: "docs", conflicts: [p.name], originalsGone: [p.name] }, { id: "photos", conflicts: ["a", "b"] }]
  const read = Model.parseOverview(JSON.stringify({ status: {}, folders })).overview.folders
  assert.deepEqual(read.map(f => f.originalsGone), [[p.name], []])
})

test("a node is given up after a question, and only on the device that restores", () => {
  const p = { level: "warning", kind: "restore-pending", action: "give-up-node", device: "VPS7654321", message: "not accepted yet" }
  const actions = Model.problemActions(p)
  assert.deepEqual(actions.map(a => [a.id, a.args]), [["giveUp", null]])
  assert.ok(actions[0].glyph)
  assert.equal(fr[actions[0].tip], "Ne plus attendre ce nœud")
  assert.deepEqual(Model.giveUpArgs(p), ["dismiss", "restore-pending", "--device", "VPS7654321"])
  assert.match(fr["manager.giveUpConfirm"], /%1.*ne reviendront pas.*fiche de secours/)
  assert.match(en["manager.giveUpConfirm"], /%1.*will not come back.*recovery sheet/)
  // Not for the warning of another device, nor for that of version 0.14.4,
  // which has no action.
  assert.deepEqual(Model.problemActions({ ...p, source: "PI1234567", sourceName: "pi" }), [])
  assert.deepEqual(Model.problemActions({ ...p, action: undefined }), [])
})

test("the recovery sheet is laid out as the command line prints it", () => {
  const body = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567".repeat(2) + "ABCDE"
  const lines = Model.sheetLayout("X-RECOVERY-V1:" + body).split("\n")
  assert.deepEqual(lines, [
    "X-RECOVERY-V1:",
    "ABCDEF GHIJKL MNOPQR STUVWX YZ2345 67ABCD EFGHIJ KLMNOP",
    "QRSTUV WXYZ23 4567AB CDE"
  ])
  assert.equal(lines.slice(1).join("").replace(/ /g, ""), body)
})

test("problem titles and places", () => {
  const [conflict, , stale] = overview.status.problems
  assert.equal(Model.problemTitle(conflict, t), "Conflit")
  assert.equal(Model.problemWhere(conflict, overview.devices), "docs/" + conflict.name)
  assert.equal(Model.problemWhere(stale, overview.devices), "pi")
  assert.equal(Model.problemWhere({ device: "ZZZZZZZZZZ" }, []), "ZZZZZZZ")
  assert.equal(Model.problemTitle({ kind: "new-kind" }, t), "new-kind")
})

test("problems reported by another device", () => {
  const now = Date.parse("2026-12-05T12:00:00Z")
  const remote = { level: "error", kind: "root-missing", folder: "photos", message: "folder root missing",
    source: "PI1234567", sourceName: "pi", reported: "2026-12-05T11:55:00Z" }
  assert.equal(Model.problemHeading(remote, overview.devices, t), "pi · Racine absente (disque non monté ?) · photos")
  assert.equal(Model.problemMeta(remote, now, t), "folder root missing · signalé il y a 5 min")
  // Rescanning there is not possible from here.
  assert.deepEqual(Model.problemActions(remote), [])
  const notice = { level: "warning", kind: "vault-tampered", folder: "docs", device: "VPS7654321", message: "x",
    action: "dismiss", source: "PI1234567", sourceName: "pi", reported: "2026-12-05T11:00:00Z" }
  assert.deepEqual(Model.problemActions(notice)[0].args,
    ["dismiss", "vault-tampered", "--folder", "docs", "--device", "VPS7654321", "--source", "PI1234567"])
  const local = overview.status.problems[1]
  assert.equal(Model.problemHeading(local, overview.devices, t), "Racine absente (disque non monté ?) · photos")
  assert.equal(Model.problemMeta(local, now, t), "folder root missing")
})

test("without a recovery sheet, the warning says what is lost", () => {
  const p = { level: "warning", kind: "no-recovery-sheet", folder: "docs", message: "print one", action: "recovery-sheet" }
  assert.equal(Model.problemMeta(p, 0, t), fr["sheet.without"] + " · print one")
  assert.match(fr["sheet.without"], /appareils de confiance.*illisible pour toujours/)
  assert.match(en["sheet.without"], /trusted devices.*unreadable for good/)
})

test("thousands of problems of one sort do not hide the others", () => {
  const files = (kind, n, more) => Array.from({ length: n }, (_, i) => ({ level: "warning", kind, folder: "docs", name: "f" + i, action: "resolve-conflict", ...more }))
  const root = { level: "error", kind: "root-missing", folder: "photos" }
  const all = files("file-error", 5000).concat(files("conflict", 21), files("conflict", 30, { source: "PI", sourceName: "pi" }), [root])
  const shown = Model.shownProblems(all)
  assert.equal(shown.length, 20 + 1 + 21 + 20 + 1 + 1)
  assert.equal(shown[shown.length - 1], root)
  assert.deepEqual(shown.slice(0, 20), all.slice(0, 20))

  // What is left out is said, after the ones shown, and offers no action.
  const rest = shown.filter(p => p.more)
  assert.deepEqual(rest.map(p => p.more), [4980, 10])
  assert.equal(shown.indexOf(rest[0]), 20)
  assert.equal(Model.problemHeading(rest[0], [], t), "Fichier en erreur · docs · et 4980 autres")
  assert.equal(Model.problemHeading(rest[1], [], t), "pi · Conflit · docs · et 10 autres")
  assert.equal(Model.problemMeta(rest[1], 0, t), "")
  assert.deepEqual(Model.problemActions(rest[1]), [])
  assert.deepEqual(Model.shownProblems([]), [])

  // The same for the files of a folder.
  const names = Array.from({ length: 300 }, (_, i) => "f" + i)
  assert.deepEqual(Model.firstOf(names), { shown: names.slice(0, 20), more: 280 })
  assert.deepEqual(Model.firstOf(names.slice(0, 21)), { shown: names.slice(0, 21), more: 0 })
  assert.equal(Model.moreText(280, t), "et 280 autres")
})

test("what the daemon leaves out of a list is counted", () => {
  const file = i => ({ level: "warning", kind: "file-error", folder: "docs", name: "f" + i, message: "permission denied" })
  const rest = { level: "warning", kind: "file-error", folder: "docs", more: 2950, message: "2950 more files in error: the state of the folder lists them all" }
  const says = problems => Model.parseOverview(JSON.stringify({ status: { problems } })).overview
  const long = says(Array.from({ length: 50 }, (_, i) => file(i)).concat([rest]))
  assert.equal(Model.problemCount(long), 3000)
  const shown = Model.shownProblems(long.status.problems)
  assert.equal(shown.length, 21)
  assert.equal(Model.problemHeading(shown[20], [], t), "Fichier en erreur · docs · et 2980 autres")

  // One that is short enough here is shown as it came.
  const short = says([file(0), rest])
  assert.equal(Model.problemCount(short), 2951)
  assert.deepEqual(Model.shownProblems(short.status.problems), short.status.problems)
  assert.equal(Model.problemHeading(short.status.problems[1], [], t), "Fichier en erreur · docs · et 2950 autres")
  assert.equal(Model.problemMeta(short.status.problems[1], 0, t), "")
})

test("a device is removed from the group, or from this computer only", () => {
  const out = { kind: "self-revoked", device: "PI1234567" }
  const why = (status, id) => Model.hereOnly(Object.assign({ problems: [] }, status), id, t)
  assert.equal(why({}, "XPS"), "")
  assert.match(why({ problems: [out] }, "XPS"), /^Cet ordinateur ne fait plus partie du groupe/)
  // The one that removed this computer goes with it.
  assert.equal(why({ problems: [out] }, "PI1234567"), "")
  // In another group since, and the warning of another device.
  assert.equal(why({ problems: [{ kind: "self-revoked" }, Object.assign({ source: "VPS7654321" }, out)] }, "XPS"), "")
  assert.match(why({ untrusted: true }, "XPS"), /^Cet ordinateur est un nœud non fiable/)
})

test("folder and device lines", () => {
  const f = overview.folders[0]
  assert.equal(Model.folderMeta(f, t), "3 à recevoir · 12 fichiers · 3.4 Mo")
  assert.equal(Model.folderMeta({ paused: true, localFiles: 0, localBytes: 0 }, t), "suspendu · 0 fichiers · 0 o")
  assert.equal(Model.folderMeta({ type: "vault", state: "idle", localFiles: 2, localBytes: 10 }, t), "à jour · coffre chiffré · 2 fichiers · 10 o")
  // Up to date, and not the same as on the other devices.
  const own = { type: "receiveonly", state: "idle", localFiles: 2, localBytes: 10, receiveOnlyChanges: 1 }
  assert.equal(Model.folderMeta(own, t), "à jour · 1 changement non envoyé · 2 fichiers · 10 o")
  assert.equal(Model.folderMeta({ ...own, receiveOnlyChanges: 3 }, t), "à jour · 3 changements non envoyés · 2 fichiers · 10 o")
  assert.equal(Model.folderTitle(f), "Documents")
  const now = Date.parse("2026-12-01T13:00:00Z")
  assert.equal(Model.deviceMeta(overview.devices[0], now, t), "vu il y a 3 h · de confiance · pivot")
  assert.equal(Model.deviceMeta({ connected: true, trust: "untrusted" }, now, t), "connecté · non fiable")
  // Never seen here, seen through the hub ten minutes ago.
  const via = { trust: "untrusted", seenVia: { at: "2026-12-01T12:50:00Z", device: "X", name: "xps" } }
  assert.equal(Model.deviceMeta(via, now, t), "vu via xps il y a 10 min · non fiable")
  assert.equal(Model.relativeTime("", now, t), "jamais")
  assert.equal(Model.relativeTime("2026-12-01T12:59:30Z", now, t), "à l'instant")
  assert.equal(Model.relativeTime("2026-11-28T13:00:00Z", now, t), "il y a 3 j")
})

test("an offered folder gets a path under the home folder", () => {
  assert.equal(Model.suggestedPath("Musique", "music"), "~/Musique")
  assert.equal(Model.suggestedPath("", "a/b"), "~/a-b")
  assert.equal(Model.suggestedPath("..", "x"), "~/Sync")
  assert.equal(Model.suggestedPath("../..", "x"), "~/-..")
  assert.equal(Model.suggestedPath(".config", "x"), "~/config")
})

test("the address of a folder names that folder", () => {
  for (const place of ["/home/moi/Cours C#", "/home/moi/Quoi ? 2024", "/home/moi/50% fini", "/home/moi/été;a&b=c+d", "/"])
    assert.equal(decodeURIComponent(new URL(Model.fileUrl(place)).pathname), place)
  assert.equal(Model.fileUrl("/home/moi/Cours C#"), "file:///home/moi/Cours%20C%23")
})

test("pairing offer: QR matrix validated", () => {
  const rows = ["101", "010", "111"]
  const ok = Model.parseOffer(JSON.stringify({ payload: "x://pair?id=1", expires: "2026-12-01T13:05:00Z", qr: { size: 3, rows } }))
  assert.equal(ok.ok, true)
  assert.equal(ok.size, 3)
  assert.equal(Model.parseOffer(JSON.stringify({ payload: "x", qr: { size: 3, rows: ["10", "010", "111"] } })).ok, false)
  assert.equal(Model.parseOffer(JSON.stringify({ payload: "x", qr: { size: 2, rows } })).ok, false)
  assert.equal(Model.parseOffer(JSON.stringify({ payload: "x", qr: { size: 3, rows: ["102", "010", "111"] } })).ok, false)
  assert.equal(Model.parseOffer("not json").ok, false)
  const now = Date.parse("2026-12-01T13:00:00Z")
  assert.equal(Model.remainingSeconds(ok.expires, now), 300)
  assert.equal(Model.formatCountdown(300), "5:00")
  assert.equal(Model.formatCountdown(65), "1:05")
})

test("commands and errors", () => {
  assert.deepEqual(Model.cli("", ["rescan", "docs"], false), [Model.CLI, "rescan", "docs"])
  assert.deepEqual(Model.cli("/run/s.sock", ["overview"], true), [Model.CLI, "--socket", "/run/s.sock", "--json", "overview"])
  assert.equal(Model.errorText("erreur : folder docs: not found\n"), "folder docs: not found")
  assert.equal(Model.errorText("", "boom"), "boom")
})

test("what failed is said after what was asked", () => {
  assert.equal(Model.named("Partager", "Documents", "xps"), "Partager · Documents · xps")
  assert.equal(Model.named("Rescanner", "", undefined), "Rescanner")
  assert.equal(Model.folderName("docs", overview.folders), "Documents")
  assert.equal(Model.folderName("gone", overview.folders), "gone")
  for (const texts of [fr, en]) assert.match(texts["error.failed"], /^%1.*%2$/)
})

test("a command without an answer may have been done, unless the daemon was not there", () => {
  const client = fs.readFileSync(path.join(__dirname, "..", "..", "core", "api", "api.go"), "utf8")
  assert.ok(client.includes('"daemon not reachable on %s: %w"'), "the client says it in another way")
  const lost = why => `erreur : daemon not reachable on /run/hlekkr.sock: Delete "http://local/devices/XPS": ${why}\n`
  assert.equal(Model.outage(lost("dial unix /run/hlekkr.sock: connect: no such file or directory")), "error.daemon")
  assert.equal(Model.outage(lost("EOF")), "error.silent")
  assert.equal(Model.outage(""), "error.silent")
  assert.equal(Model.outage("erreur : folder docs is paused\n"), "")
  for (const texts of [fr, en]) assert.ok(texts["error.daemon"] && texts["error.silent"])
})

test("management: who a folder is shared with, and what can be shared", () => {
  const devices = [
    { id: "PHONE", name: "Pixel" },
    { id: "LAPTOP", name: "x13" },
    { id: "NODE", name: "vps", trust: "untrusted" }
  ]
  const docs = { id: "docs", devices: ["LAPTOP", "GONE"] }
  const vault = { id: "v", type: "vault", devices: ["LAPTOP"] }
  const shared = Model.folderDevices(docs, devices)
  assert.deepEqual(shared.map(s => s.id), ["LAPTOP", "GONE"])
  assert.equal(shared[0].device.name, "x13")
  assert.equal(shared[1].device, null)
  assert.deepEqual(Model.shareCandidates(docs, devices).map(d => d.id), ["PHONE", "NODE"])
  assert.deepEqual(Model.shareCandidates({ id: "new" }, devices).length, 3)
  assert.deepEqual(Model.deviceFolders("LAPTOP", [docs, vault]).map(f => f.id), ["docs", "v"])
  assert.deepEqual(Model.deviceFolders("PHONE", [docs, vault], false).map(f => f.id), ["docs"])
})

test("management: a new folder gets a valid ID of its own, never just its name", () => {
  const valid = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/
  assert.equal(Model.newFolderId("Été 2026", "ab12c"), "ete-2026-ab12c")
  assert.equal(Model.newFolderId("", "ab12c"), "folder-ab12c")
  assert.equal(Model.newFolderId("../x", "ZZ"), "x-zz")
  assert.match(Model.newFolderId("a".repeat(80), "ab12c"), valid)
  const tail = Model.randomTail(() => 0.999)
  assert.match(tail, /^[a-z0-9]{5}$/)
  assert.notEqual(Model.randomTail(), Model.randomTail(() => 0))
  assert.equal(Model.labelFromPath("/home/me/Musique/"), "Musique")
  assert.deepEqual(Model.addFolderArgs(" ~/Musique ", "", "sendonly", ["PHONE"], "ab12c"),
    ["folder", "add", "musique-ab12c", "--label", "Musique", "--type", "sendonly", "--device", "PHONE", "--", "~/Musique"])
  assert.deepEqual(Model.addFolderArgs("/srv/a", "Archives", "sendreceive", [], "x"),
    ["folder", "add", "archives-x", "--label", "Archives", "--", "/srv/a"])
  assert.deepEqual(Model.addFolderArgs("/srv/a", "A", "--evil", [], "x"), ["folder", "add", "a-x", "--label", "A", "--", "/srv/a"])
  assert.deepEqual(Model.acceptArgs("music", " ~/Musique "), ["folder", "add", "music", "--", "~/Musique"])
})

test("management: pairing grants and adoption accept only a join string", () => {
  assert.deepEqual(Model.pairArgs(false, []), ["pair"])
  assert.deepEqual(Model.pairArgs(true, ["docs", "music"]), ["pair", "--trust", "untrusted", "--folder", "docs", "--folder", "music"])
  // The string itself goes by the standard input.
  assert.deepEqual(Model.adoptArgs(false, ["docs"]), ["adopt", "-", "--folder", "docs"])
  assert.deepEqual(Model.adoptArgs(true, []), ["adopt", "-", "--trust", "untrusted"])
  assert.equal(Model.joinString(" x://join?id=AB&k=1 \n"), "x://join?id=AB&k=1")
  for (const text of ["--socket /tmp/s", "x://pair?id=AB", "x://join?id=AB extra", "x://join?id=AB\nextra", "", undefined])
    assert.equal(Model.joinString(text), "")
})
