// Which problems deserve a system notification: each one once, when it has
// lasted, and again if it comes back; the rules of the daemon's own
// notifications (cmd/hlekkrd/notify.go). Pure functions, so that node can
// test them (tests/notices.test.js).

// LASTS: a problem gone sooner was a passing state.
var LASTS = 5000

function key(p) {
  return [p.kind, p.folder, p.device, p.name, p.source].map(function (part) { return part || "" }).join("|")
}

// check compares the problems of now with memory, what the last check
// returned ({} at first): fresh are the ones to notify, waiting says that
// another check is due though nothing changes.
function check(memory, problems, nowMs) {
  var next = {}
  var fresh = []
  var waiting = false
  for (var i = 0; i < problems.length; i++) {
    var k = key(problems[i])
    var known = memory[k] || { since: nowMs, told: false }
    var told = known.told || nowMs - known.since >= LASTS
    if (told && !known.told) fresh.push(problems[i])
    if (!told) waiting = true
    next[k] = { since: known.since, told: told }
  }
  return { memory: next, fresh: fresh, waiting: waiting }
}

if (typeof module !== "undefined") {
  module.exports = { LASTS: LASTS, check: check }
}
