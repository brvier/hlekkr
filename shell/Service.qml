import QtQuick
import Quickshell
import Quickshell.Io
import "Model.js" as Model

// Talks to the daemon only through its command-line client, like the other
// Omarchy panels do with their tools: one overview per refresh, a long-lived
// event follower that triggers refreshes, and one action at a time.
Item {
  id: root

  property var settings: ({})
  property var strings: null
  property bool panelOpen: false

  property bool online: false
  // Not online, but not stopped either: the daemon takes connections and does
  // not answer them.
  property bool silent: false
  property bool loaded: false
  property var overview: Model.parseOverview("").overview
  property string actionStatus: ""
  property string lastError: ""

  // The pairing code on show (Model.parseOffer), null without one.
  property var offer: null

  readonly property string socket: String(setting("socket", "") || "")
  readonly property int refreshIntervalSec: intSetting("refreshIntervalSec", 30, 5, 3600)
  readonly property string syncState: Model.barState(overview, online, silent)
  readonly property int problemCount: online ? Model.problemCount(overview) : 0
  readonly property bool hasErrors: online && Model.hasErrors(overview)

  // Something was asked, and the overview does not say yet what became of it:
  // the reply is awaited, or the overview that follows it.
  readonly property bool working: _calls > 0 || _read < _awaited
  // The same, and never less than a double click: what is asked with one is
  // asked once, even when the rows have moved under the pointer in between.
  readonly property bool busy: working || doubleClick.running
  // It takes long enough to be said.
  property bool slow: false

  // How long a read and an action wait for the daemon, in milliseconds,
  // before it is said to be stuck. An action may take long: more than what
  // the daemon allows itself for the longest one, a pairing that finds nobody
  // (a minute).
  property int readPatience: 10000
  property int actionPatience: 90000

  // What became of a call(); error is never empty when ok is false.
  signal replied(int id, bool ok, string reply, string error)

  property var _queue: []
  property int _lastCall: 0
  property int _calls: 0
  // The calls whose outcome is shown here, with the words for it (announce).
  property var _announced: ({})

  // The overviews are numbered: the last one asked for, the last one read,
  // and the first one that shows what the last action did.
  property int _asked: 0
  property int _read: 0
  property int _awaited: 0
  property bool _again: false
  property double _readAt: 0
  property string _overviewText: ""

  // When the daemon gave its last code and until when it can be used, what is
  // wanted ("", "new" or "shown") with which grant, and the call in progress
  // about it, which asks for a code or cancels one.
  property double _codeSince: 0
  property double _codeEnd: 0
  property string _codeWish: ""
  property var _codeArgs: []
  property int _codeCall: 0
  property bool _cancelling: false

  function setting(name, fallback) {
    var value = settings ? settings[name] : undefined
    return value === undefined || value === null ? fallback : value
  }

  function intSetting(name, fallback, min, max) {
    var n = parseInt(String(setting(name, fallback)), 10)
    if (!isFinite(n)) n = fallback
    return Math.max(min, Math.min(max, n))
  }

  function t(key, fallback) {
    return strings ? strings.t(key) : (fallback || key)
  }

  function refresh() {
    if (reading.running) {
      _again = true
      return
    }
    _again = false
    _asked++
    reading.start(["overview"], true)
  }

  // soon is for an event, which may change the overview: one refresh for all
  // those of a moment, and no more than one a second. The timer is not
  // started again by the next event: a flow of them would never let it end.
  function soon() {
    if (refreshSoon.running) return
    refreshSoon.interval = Math.max(300, 1000 - (Date.now() - _readAt))
    refreshSoon.start()
  }

  // call runs one hlekkrctl command that someone asked for, after those
  // already asked. Its outcome comes back in replied() with the number returned
  // here; it is for the caller to show it, which announce has this do instead.
  // input is a line for its standard input, for what must not be among its
  // arguments: every user of the computer can read those.
  function call(args, json, input) {
    actionStatus = ""
    lastError = ""
    return _add(args, json, input)
  }

  function _add(args, json, input) {
    _queue = _queue.concat([{ id: ++_lastCall, args: args, json: json === true, input: input || "" }])
    _calls++
    _next()
    return _lastCall
  }

  // announce has the outcome of a call shown here, for a view that may be gone
  // by then: words.done for a moment when it succeeds; when it fails, the
  // reason, until it is dismissed, after what was asked (words.name).
  // words.undone says it better when it is certain that nothing was done.
  function announce(id, words) {
    _announced[id] = words
  }

  // run is a call that reports for itself.
  function run(args, words) {
    announce(call(args), words)
  }

  function _failure(words, error, away) {
    return Model.fill(t("error.failed"), away && words.undone || words.name, error)
  }

  function _next() {
    if (acting.running || _queue.length === 0) return
    var job = _queue[0]
    _queue = _queue.slice(1)
    acting.callId = job.id
    acting.start(job.args, job.json, job.input)
  }

  function _replied(id, ok, reply, error, away) {
    // The overview read so far may be from before this command.
    _awaited = _asked + 1
    _calls--
    refresh()
    if (id === _codeCall) _codeReplied(ok, reply, error, away)
    if (id in _announced) {
      if (ok) say(_announced[id].done || t("done", "Done"))
      else lastError = _failure(_announced[id], error, away)
      delete _announced[id]
    }
    replied(id, ok, reply, error)
    _next()
  }

  // say shows a word for a moment. It does not hide what failed.
  function say(text) {
    actionStatus = text
    actionStatusTimer.restart()
  }

  // showCode asks for a pairing code, with the trust and the folders it gives.
  // There is one at a time, and none out of sight: a code opens the group to
  // whoever has it. The one before is cancelled first; dropCode cancels the
  // one on show, or the one on its way as soon as it is there.
  function showCode(untrusted, folderIds) {
    actionStatus = ""
    lastError = ""
    _codeArgs = Model.pairArgs(untrusted, folderIds || [])
    _codeWish = "new"
    _nextCode()
  }

  function dropCode() {
    _codeWish = ""
    _nextCode()
  }

  // _nextCode takes the next step towards the code that is wanted, one command
  // at a time. A code that was given is cancelled before anything else, unless
  // it has expired: the cancellation reaches every code of the daemon, those
  // another program shows too.
  function _nextCode() {
    if (_codeCall !== 0 || _codeWish === "shown") return
    offer = null
    _cancelling = _codeEnd > Date.now()
    if (_cancelling) {
      _codeCall = _add(["pair", "cancel"])
    } else if (_codeWish === "new") {
      _codeWish = "shown"
      _codeCall = _add(_codeArgs, true)
    }
  }

  function _codeReplied(ok, reply, error, away) {
    _codeCall = 0
    var code = Model.parseOffer(reply)
    // A daemon that is not there has no code to cancel: it only keeps them in
    // its memory.
    if ((!ok && !(_cancelling && away)) || (_codeWish === "shown" && !code.ok)) {
      // A code that could not be cancelled is again the next time.
      _codeWish = ""
      lastError = _failure({ name: t(_cancelling ? "pair.cancelCode" : "manager.showCode") }, error || t("error.silent"), away)
      return
    }
    _codeSince = Date.now()
    _codeEnd = code.ok ? Date.parse(code.expires) : 0
    if (_codeWish === "shown") offer = code
    _nextCode()
  }

  // _forgetCode is for a daemon that has started again since it gave a code: it
  // only keeps them in its memory. The end of its events says less: it may go
  // on, and a code that is still good must not go out of sight.
  function _forgetCode(next) {
    if (_codeEnd <= Date.now() || !Model.restarted(overview, next, _codeSince)) return
    _codeEnd = 0
    if (!offer) return
    offer = null
    lastError = t("pair.lost")
  }

  function _folderName(id) { return Model.folderName(id, overview.folders) }
  function _deviceName(id) { return Model.deviceName(id, overview.devices) }

  function share(folderId, deviceId) {
    run(["folder", "share", folderId, deviceId],
      { name: Model.named(t("manager.share"), _folderName(folderId), _deviceName(deviceId)) })
  }

  function unshare(folderId, deviceId) {
    run(["folder", "unshare", folderId, deviceId],
      { name: Model.named(t("manager.unshare"), _folderName(folderId), _deviceName(deviceId)) })
  }

  function removeFolder(folderId) {
    var name = _folderName(folderId)
    run(["folder", "remove", folderId],
      { name: Model.named(t("manager.stop"), name), undone: Model.fill(t("manager.stopUndone"), name) })
  }

  function revoke(deviceId) {
    var name = _deviceName(deviceId)
    run(["device", "remove", deviceId],
      { name: Model.named(t("manager.revoke"), name), undone: Model.fill(t("manager.revokeUndone"), name) })
  }

  // ignoreOffered stops proposing a folder here; adding it accepts it still.
  function ignoreOffered(folder) {
    if (!folder) return
    var name = Model.folderTitle(folder)
    run(["folder", "ignore", folder.id], { done: t("offered.ignored", "No longer proposed"),
      name: Model.named(t("manager.ignore"), name), undone: Model.fill(t("manager.ignoreUndone"), name) })
  }

  function setPaused(folder, paused) {
    run(["folder", paused ? "pause" : "resume", folder.id],
      { name: Model.named(t(paused ? "action.pause" : "action.resume"), Model.folderTitle(folder)) })
  }

  function openFolder(folder) {
    if (folder && folder.path) Qt.openUrlExternally(Model.fileUrl(folder.path))
  }

  // copy gives the text to wl-copy on its standard input, never as an
  // argument: every user of the computer can read those, for as long as
  // wl-copy serves the clipboard, and a pairing code opens the group.
  function copy(text) {
    lastError = ""
    copying.text = String(text)
    copying.done = false
    copying.stdinEnabled = true
    copying.running = true
  }

  // openView opens the desktop application on one of its views, on the same
  // socket as the panel.
  function openView(view) {
    Quickshell.execDetached(Model.app(root.socket, view))
  }

  // Whether the desktop application is installed (package hlekkr-desktop).
  property bool hasApp: false
  Process {
    running: true
    command: ["sh", "-c", "command -v \"$1\" >/dev/null", "sh", Model.APP]
    onExited: function(exitCode) { root.hasApp = exitCode === 0 }
  }

  onPanelOpenChanged: if (panelOpen) refresh()
  // What went well before is not what is said last.
  onLastErrorChanged: if (lastError !== "") actionStatus = ""
  onWorkingChanged: {
    if (working) doubleClick.restart()
    else slow = false
  }
  // The shell takes its plugins away, to load them again for instance: no code
  // stays that nobody sees, not even the one on its way. There is no time left
  // for a command of the queue.
  Component.onDestruction: if (_codeCall !== 0 || _codeEnd > Date.now()) Quickshell.execDetached(Model.cli(socket, ["pair", "cancel"], false))

  Timer {
    // Periodic refresh; faster while the panel is open so progress moves.
    interval: root.panelOpen ? 2000 : root.refreshIntervalSec * 1000
    repeat: true
    running: true
    triggeredOnStart: true
    onTriggered: root.refresh()
  }

  Timer {
    id: refreshSoon
    onTriggered: root.refresh()
  }

  Timer {
    id: actionStatusTimer
    interval: 2500
    onTriggered: root.actionStatus = ""
  }

  Timer {
    id: doubleClick
    interval: Qt.styleHints.mouseDoubleClickInterval
  }

  Timer {
    interval: 600
    running: root.working
    onTriggered: root.slow = true
  }

  // Command: one run of hlekkrctl at a time, which waits forever for a daemon
  // that is stuck. It is stopped after a while (late).
  component Command: Process {
    id: program

    property int patience: 0
    property bool late: false
    // What is left to write on its standard input.
    property string line: ""
    // Negative when it could not even start: nothing says it has exited then.
    property int exitCode: -1
    readonly property Timer limit: Timer {
      interval: program.patience
      onTriggered: {
        program.late = true
        program.running = false
      }
    }

    // away: the daemon was not there, so nothing was done.
    signal ended(bool ok, string reply, string error, bool away)

    function start(args, json, input) {
      command = Model.cli(root.socket, args, json)
      line = input ? input + "\n" : ""
      stdinEnabled = line !== ""
      late = false
      exitCode = -1
      limit.restart()
      running = true
    }

    stdout: StdioCollector { id: output; waitForEnd: true }
    stderr: StdioCollector { id: errors; waitForEnd: true }
    onStarted: {
      if (line === "") return
      write(line)
      line = ""
      stdinEnabled = false
    }
    onExited: function(code) { exitCode = code }
    onRunningChanged: {
      if (running) return
      limit.stop()
      var reply = exitCode < 0 ? "" : output.text
      var outage = exitCode === 0 ? "" : late ? "error.silent" : exitCode < 0 ? "error.daemon" : Model.outage(errors.text || reply)
      var error = exitCode === 0 ? "" : outage !== "" ? root.t(outage) : Model.errorText(errors.text, reply)
      ended(exitCode === 0, reply, error, outage === "error.daemon")
    }
  }

  Command {
    id: reading
    patience: root.readPatience
    onEnded: function(ok, reply) {
      root._read = root._asked
      root._readAt = Date.now()
      // The same text changes nothing: thousands of files in error are not
      // gone through again every two seconds.
      var parsed = ok && reply !== root._overviewText ? Model.parseOverview(reply) : null
      if (parsed) ok = parsed.ok
      if (parsed && ok) {
        root._forgetCode(parsed.overview)
        root.overview = parsed.overview
        root._overviewText = reply
      }
      root.online = ok
      root.silent = late
      root.loaded = true
      // The follower stops with the daemon; start it again when it is back.
      if (ok && !events.running) events.running = true
      if (root._again) root.refresh()
    }
  }

  Command {
    id: acting
    property int callId: 0
    patience: root.actionPatience
    onEnded: function(ok, reply, error, away) { root._replied(callId, ok, reply, error, away) }
  }

  // Every event the daemon publishes may change the overview.
  Process {
    id: events
    command: Model.cli(root.socket, ["events", "--follow"], true)
    running: false
    stdout: SplitParser {
      onRead: function(line) {
        var e = null
        try { e = JSON.parse(line) } catch (x) {}
        // The device that has the code is in: the code is spent.
        if (e && e.type === "device-paired" && root.offer && Date.parse(e.time) >= root._codeSince) {
          root._codeEnd = 0
          root.offer = null
          root.say(Model.fill(root.t("pair.done"), Model.clean(e.name)))
        }
        root.soon()
      }
    }
    onExited: restartEvents.restart()
  }

  Timer {
    id: restartEvents
    interval: 5000
    onTriggered: root.refresh()
  }

  Process {
    id: copying
    property string text: ""
    property bool done: false
    command: ["wl-copy", "--type", "text/plain"]
    onStarted: {
      write(text)
      text = ""
      stdinEnabled = false
    }
    onExited: function(exitCode) { done = exitCode === 0 }
    onRunningChanged: {
      if (running) return
      if (done) root.say(root.t("pair.copied"))
      else root.lastError = root.t("error.copy")
    }
  }
}
