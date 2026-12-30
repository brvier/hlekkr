// Tests of the desktop application's pure JavaScript: the requests it sends
// to the local API and its icons. Run by `make shell-test`.
const test = require("node:test")
const assert = require("node:assert")
const Requests = require("../src/Requests.js")
const Icons = require("../src/Icons.js")
const Model = require("../../shell/Model.js")

test("every action a problem offers has a request and an icon", () => {
  const problems = [
    { kind: "mass-deletion", action: "confirm-deletions", folder: "docs" },
    { kind: "conflict", action: "resolve-conflict", folder: "docs", name: "a.conflict-x" },
    { kind: "key-rotation-needed", action: "rotate-key", folder: "docs" },
    { kind: "untrusted-statement", action: "dismiss", device: "DEV" },
    { kind: "root-missing", folder: "docs" },
  ]
  let seen = 0
  for (const p of problems) {
    for (const action of Model.problemActions(p)) {
      seen++
      // Deletions are applied after a question, with their number.
      const request = action.id === "confirm" ? Requests.confirmDeletions(p.folder, 12) : Requests.forProblem(p, action.id)
      assert.ok(request, `no request for ${action.id}`)
      assert.strictEqual(request.method, "POST")
      assert.ok(Icons.PATHS[Icons.ACTIONS[action.id]], `no icon for ${action.id}`)
    }
  }
  assert.strictEqual(seen, 7)
  assert.strictEqual(Requests.forProblem(problems[0], "unknown"), null)
})

test("a node is given up by its own request, after a question", () => {
  const p = { kind: "restore-pending", action: "give-up-node", device: "NODE", message: "not accepted yet" }
  const [action] = Model.problemActions(p)
  assert.ok(Icons.PATHS[Icons.ACTIONS[action.id]])
  // Nothing sends it as it does the actions that take no question.
  assert.strictEqual(Requests.forProblem(p, action.id), null)
  assert.deepStrictEqual(Requests.giveUp(p),
    { method: "POST", path: "/problems/dismiss", body: { kind: "restore-pending", device: "NODE" } })
})

test("no more deletions are applied than the person was shown", () => {
  assert.strictEqual(Requests.forProblem({ action: "confirm-deletions", folder: "docs" }, "confirm"), null)
  assert.deepStrictEqual(Requests.confirmDeletions("docs", 12),
    { method: "POST", path: "/folders/docs/confirm-deletions", body: { count: 12 } })
})

test("a conflict is resolved by naming what to keep", () => {
  const p = { kind: "conflict", action: "resolve-conflict", folder: "docs", name: "a.conflict-x" }
  assert.deepStrictEqual(Requests.forProblem(p, "both"), {
    method: "POST",
    path: "/conflicts/resolve",
    body: { folder: "docs", name: "a.conflict-x", keep: "both" },
  })
})

test("dismissing another device's problem names its source", () => {
  const p = { kind: "vault-tampered", action: "dismiss", device: "NODE", source: "PHONE" }
  assert.deepStrictEqual(Requests.forProblem(p, "dismiss").body, { kind: "vault-tampered", device: "NODE", source: "PHONE" })
})

test("identifiers are escaped in paths", () => {
  assert.strictEqual(Requests.setPaused("a b/c", true).path, "/folders/a%20b%2Fc/pause")
  assert.strictEqual(Requests.setPaused("docs", false).path, "/folders/docs/resume")
  assert.strictEqual(Requests.unshare("docs", "AB/CD").path, "/folders/docs/devices/AB%2FCD")
  assert.strictEqual(Requests.unshare("docs", "ABCD").method, "DELETE")
  assert.strictEqual(Requests.revoke("ABCD").path, "/devices/ABCD")
  assert.strictEqual(Requests.ignore("photos").path, "/offered/photos/ignore")
})

test("a request without a body says so", () => {
  assert.strictEqual(Requests.removeFolder("docs").body, null)
  assert.deepStrictEqual(Requests.share("docs", "ABCD").body, { device: "ABCD" })
})

test("an offered folder is accepted under its own id", () => {
  assert.deepStrictEqual(Requests.accept("photos", " ~/Photos "), {
    method: "POST",
    path: "/folders",
    body: { id: "photos", path: "~/Photos" },
  })
})

test("a new folder says only what is not the default", () => {
  assert.deepStrictEqual(Requests.createFolder("docs-x", "~/Docs", "Docs", "sendreceive", []).body,
    { id: "docs-x", path: "~/Docs", label: "Docs" })
  assert.deepStrictEqual(Requests.createFolder("docs-x", "~/Docs", "Docs", "sendonly", ["A", "B"]).body,
    { id: "docs-x", path: "~/Docs", label: "Docs", type: "sendonly", devices: ["A", "B"] })
})

test("pairing grants trust and folders", () => {
  assert.deepStrictEqual(Requests.pairing(false, []).body, {})
  assert.deepStrictEqual(Requests.pairing(true, ["docs"]).body, { trust: "untrusted", folders: ["docs"] })
  assert.deepStrictEqual(Requests.adopt(" x://join?abc ", false, ["docs"]).body, { payload: "x://join?abc", folders: ["docs"] })
  assert.deepStrictEqual(Requests.use("x://pair?abc").body, { payload: "x://pair?abc" })
})

test("only pairing and adoption strings are recognized", () => {
  assert.ok(Requests.isPairString(" x://pair?abc "))
  assert.ok(!Requests.isPairString("x://join?abc"))
  assert.ok(!Requests.isPairString("pair?abc"))
  assert.ok(!Requests.isPairString("x://pair?a b"))
  assert.ok(Requests.isJoinString("x://join?abc"))
  assert.ok(!Requests.isJoinString("x://pair?abc"))
  assert.ok(!Requests.isJoinString(""))
})

test("every icon a state or an action names is drawn", () => {
  for (const name of Object.values(Icons.ACTIONS).concat(Object.values(Icons.STATES)))
    assert.ok(Icons.PATHS[name], `no path for ${name}`)
  for (const state of ["ok", "syncing", "problem", "offline", "silent"])
    assert.ok(Icons.STATES[state], `no icon for ${state}`)
})
