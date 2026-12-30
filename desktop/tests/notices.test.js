const test = require("node:test")
const assert = require("node:assert")
const { LASTS, QUIET, check } = require("../src/Notices.js")

const conflict = { kind: "conflict", folder: "docs", name: "a.conflict-X.txt" }
const root = { kind: "root-missing", folder: "photos" }
const told = (r) => r.notices.map((n) => n.problems)

test("a problem is told once, when it has lasted", () => {
  let r = check({}, [conflict], 1000)
  assert.deepStrictEqual(told(r), [])
  assert.ok(r.waiting)
  r = check(r.memory, [conflict, root], 1000 + LASTS)
  assert.deepStrictEqual(told(r), [[conflict]])
  assert.ok(r.waiting)
  r = check(r.memory, [conflict, root], 1000 + 2 * LASTS)
  assert.deepStrictEqual(told(r), [[root]])
  assert.ok(!r.waiting)
  r = check(r.memory, [conflict, root], 1000 + 2 * QUIET)
  assert.deepStrictEqual(told(r), [])
})

test("a problem that passes is not told, one that comes back is told again", () => {
  let r = check({}, [root], 0)
  r = check(r.memory, [], 1000)
  r = check(r.memory, [root], LASTS)
  assert.deepStrictEqual(told(r), [])
  r = check(r.memory, [root], 2 * LASTS)
  assert.deepStrictEqual(told(r), [[root]])
  r = check(r.memory, [], 3 * LASTS)
  r = check(r.memory, [root], 4 * LASTS)
  r = check(r.memory, [root], 5 * LASTS)
  assert.deepStrictEqual(told(r), [])
  assert.ok(r.waiting)
  r = check(r.memory, [root], 2 * LASTS + QUIET)
  assert.deepStrictEqual(told(r), [[root]])
})

test("the same problem on another device is another one", () => {
  let r = check({}, [root], 0)
  r = check(r.memory, [root], LASTS)
  const remote = { ...root, source: "PI" }
  r = check(r.memory, [root, remote], 2 * LASTS)
  r = check(r.memory, [root, remote], 3 * LASTS)
  assert.deepStrictEqual(told(r), [[remote]])
})

test("files that fail one after the other are told together, once a minute", () => {
  const problems = []
  const sent = []
  let r = { memory: {} }
  for (let now = 0; now <= LASTS + QUIET; now += 1000) {
    if (now < QUIET) problems.push({ kind: "file-error", folder: "docs", name: String(now) })
    r = check(r.memory, problems, now)
    sent.push(...r.notices)
  }
  assert.deepStrictEqual(sent.map((n) => n.problems.length), [1, 59])
  assert.ok(!r.waiting)
})

test("the entry that stands for others counts for them", () => {
  const rest = { kind: "conflict", folder: "docs", more: 40 }
  let r = check({}, [conflict, rest], 0)
  r = check(r.memory, [conflict, rest], LASTS)
  assert.deepStrictEqual(r.notices.map((n) => n.count), [41])
})
