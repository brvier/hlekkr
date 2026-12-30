// Which problems deserve a system notification, by the rules of the daemon's
// own (cmd/hlekkrd/notify.go): each one once, when it has lasted, and again
// if it comes back; those of one kind on one device together, and at most
// once a minute. Pure functions, so that node can test them
// (tests/notices.test.js).

// LASTS: a problem gone sooner was a passing state.
var LASTS = 5000
// QUIET is how long a kind waits after a notification.
var QUIET = 60000

function join(parts) {
  return parts.map(function (part) { return part || "" }).join("|")
}

// check compares the problems of now with memory, what the last check
// returned ({} at first). notices are those to send: the problems of each,
// and how many they stand for (the daemon cuts its long lists). waiting says
// that another check is due though nothing changes.
function check(memory, problems, nowMs) {
  var before = memory.problems || {}
  var last = memory.kinds || {}
  var next = {}
  var kinds = {}
  var notices = []
  var due = {}
  var waiting = false
  for (var k in last) if (nowMs - last[k] < QUIET) kinds[k] = last[k]
  for (var i = 0; i < problems.length; i++) {
    var p = problems[i]
    var id = join([p.kind, p.folder, p.device, p.name, p.source])
    var kind = join([p.kind, p.source])
    var known = before[id] || { since: nowMs, told: false }
    var tell = !known.told && nowMs - known.since >= LASTS && kinds[kind] === undefined
    if (tell) {
      if (!due[kind]) notices.push(due[kind] = { problems: [], count: 0 })
      due[kind].problems.push(p)
      due[kind].count += Math.max(p.more || 0, 1)
    }
    next[id] = { since: known.since, told: known.told || tell }
    if (!next[id].told) waiting = true
  }
  for (var told in due) kinds[told] = nowMs
  return { memory: { problems: next, kinds: kinds }, notices: notices, waiting: waiting }
}

if (typeof module !== "undefined") {
  module.exports = { LASTS: LASTS, QUIET: QUIET, check: check }
}
