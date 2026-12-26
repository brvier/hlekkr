const test = require("node:test")
const assert = require("node:assert")
const { LASTS, check } = require("../src/Notices.js")

const conflict = { kind: "conflict", folder: "docs", name: "a.conflict-X.txt" }
const root = { kind: "root-missing", folder: "photos" }

test("a problem is told once, when it has lasted", () => {
  let r = check({}, [conflict], 1000)
  assert.deepStrictEqual(r.fresh, [])
  assert.ok(r.waiting)
  r = check(r.memory, [conflict, root], 1000 + LASTS)
  assert.deepStrictEqual(r.fresh, [conflict])
  assert.ok(r.waiting)
  r = check(r.memory, [conflict, root], 1000 + 2 * LASTS)
  assert.deepStrictEqual(r.fresh, [root])
  assert.ok(!r.waiting)
  r = check(r.memory, [conflict, root], 1000 + 9 * LASTS)
  assert.deepStrictEqual(r.fresh, [])
})

test("a problem that passes is not told, one that comes back is told again", () => {
  let r = check({}, [root], 0)
  r = check(r.memory, [], 1000)
  r = check(r.memory, [root], LASTS)
  assert.deepStrictEqual(r.fresh, [])
  r = check(r.memory, [root], 2 * LASTS)
  assert.deepStrictEqual(r.fresh, [root])
  r = check(r.memory, [], 3 * LASTS)
  r = check(r.memory, [root], 4 * LASTS)
  r = check(r.memory, [root], 5 * LASTS)
  assert.deepStrictEqual(r.fresh, [root])
})

test("the same problem on another device is another one", () => {
  let r = check({}, [root], 0)
  r = check(r.memory, [root], LASTS)
  const remote = { ...root, source: "PI" }
  r = check(r.memory, [root, remote], 2 * LASTS)
  r = check(r.memory, [root, remote], 3 * LASTS)
  assert.deepStrictEqual(r.fresh, [remote])
})
