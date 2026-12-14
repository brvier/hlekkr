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
})

test("problem actions map to hlekkrctl commands", () => {
  const [conflict, root, stale, untrusted] = overview.status.problems
  const ids = Model.problemActions(conflict).map(a => a.args)
  assert.deepEqual(ids, [
    ["resolve", "docs", conflict.name, "--keep", "original"],
    ["resolve", "docs", conflict.name, "--keep", "conflict"],
    ["resolve", "docs", conflict.name, "--keep", "both"]
  ])
  assert.deepEqual(Model.problemActions(root).map(a => a.args), [["rescan", "photos"]])
  assert.deepEqual(Model.problemActions(stale), [])
  assert.deepEqual(Model.problemActions(untrusted)[0].args, ["dismiss", "untrusted-statement", "--device", "VPS7654321"])
  assert.deepEqual(Model.problemActions({ action: "confirm-deletions", folder: "docs" })[0].args, ["confirm-deletions", "docs"])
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
  assert.equal(Model.problemHeading(remote, overview.devices, t), "pi · Racine absente (disque non monté ?) — photos")
  assert.equal(Model.problemMeta(remote, now, t), "folder root missing · signalé il y a 5 min")
  // Rescanning there is not possible from here.
  assert.deepEqual(Model.problemActions(remote), [])
  const notice = { level: "warning", kind: "vault-tampered", folder: "docs", device: "VPS7654321", message: "x",
    action: "dismiss", source: "PI1234567", sourceName: "pi", reported: "2026-12-05T11:00:00Z" }
  assert.deepEqual(Model.problemActions(notice)[0].args,
    ["dismiss", "vault-tampered", "--folder", "docs", "--device", "VPS7654321", "--source", "PI1234567"])
  const local = overview.status.problems[1]
  assert.equal(Model.problemHeading(local, overview.devices, t), "Racine absente (disque non monté ?) — photos")
  assert.equal(Model.problemMeta(local, now, t), "folder root missing")
})

test("folder and device lines", () => {
  const f = overview.folders[0]
  assert.equal(Model.folderMeta(f, t), "3 à recevoir · 12 fichiers · 3.4 Mo")
  assert.equal(Model.folderMeta({ paused: true, localFiles: 0, localBytes: 0 }, t), "suspendu · 0 fichiers · 0 o")
  assert.equal(Model.folderMeta({ type: "vault", state: "idle", localFiles: 2, localBytes: 10 }, t), "à jour · coffre chiffré · 2 fichiers · 10 o")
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
    ["folder", "add", "musique-ab12c", "~/Musique", "--label", "Musique", "--type", "sendonly", "--device", "PHONE"])
  assert.deepEqual(Model.addFolderArgs("/srv/a", "Archives", "sendreceive", [], "x"),
    ["folder", "add", "archives-x", "/srv/a", "--label", "Archives"])
  assert.deepEqual(Model.addFolderArgs("/srv/a", "A", "--evil", [], "x"), ["folder", "add", "a-x", "/srv/a", "--label", "A"])
})

test("management: pairing grants and adoption accept only a join string", () => {
  assert.deepEqual(Model.pairArgs(false, []), ["pair"])
  assert.deepEqual(Model.pairArgs(true, ["docs", "music"]), ["pair", "--trust", "untrusted", "--folder", "docs", "--folder", "music"])
  assert.deepEqual(Model.adoptArgs(" x://join?id=AB&k=1 ", false, ["docs"]), ["adopt", "x://join?id=AB&k=1", "--folder", "docs"])
  assert.equal(Model.adoptArgs("--socket /tmp/s", false, []), null)
  assert.equal(Model.adoptArgs("x://pair?id=AB", false, []), null)
  assert.equal(Model.adoptArgs("x://join?id=AB extra", false, []), null)
  assert.equal(Model.adoptArgs("", false, []), null)
})
