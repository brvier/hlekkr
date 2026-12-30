pragma Singleton
import QtQuick

// The programs the panel runs: none is started. The test says how each ends.
QtObject {
  id: programs

  // The command lines there were, in order, and the runs in progress.
  property var lines: []
  property var runs: []

  // answer(words) gives how a program that starts ends: { code, out, err },
  // or null for one that stays, until the test ends it with end().
  property var answer: null

  function reset() {
    lines = []
    runs = []
    answer = null
  }

  function begin(run) {
    var words = Array.from(run.command)
    var number = lines.push(words)
    runs.push(run)
    run.number = number
    // Not at once: a program never ends before what started it goes on. The
    // same Process may be at its next run by then.
    Qt.callLater(function() {
      if (!run || !run.running || run.number !== number) return
      var reply = programs.answer ? programs.answer(words) : null
      if (reply) programs.end(run, reply)
    })
  }

  function end(run, reply) {
    if (run.stdout && "text" in run.stdout) run.stdout.text = reply.out || ""
    if (run.stderr) run.stderr.text = reply.err || ""
    run.code = reply.code || 0
    run.running = false
  }

  function has(words, wanted) {
    return wanted.every(function(word) { return words.indexOf(word) >= 0 })
  }

  // waiting finds the run in progress that has all these words, asked finds
  // the command lines that had them.
  function waiting(wanted) {
    return runs.filter(function(run) { return has(run.command, wanted) })[0] || null
  }

  function asked(wanted) {
    return lines.filter(function(words) { return has(words, wanted) })
  }
}
