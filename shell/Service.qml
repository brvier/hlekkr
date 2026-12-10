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
  property bool loaded: false
  property var overview: Model.parseOverview("").overview
  property string actionStatus: ""
  property string lastError: ""

  // Pairing offer being shown.
  property var offer: null
  property bool pairing: false

  readonly property string socket: String(setting("socket", "") || "")
  readonly property int refreshIntervalSec: intSetting("refreshIntervalSec", 30, 5, 3600)
  readonly property string syncState: Model.barState(overview, online)
  readonly property int problemCount: online ? Model.problemCount(overview) : 0
  readonly property bool hasErrors: online && Model.hasErrors(overview)
  readonly property bool busy: actionProcess.running || pairProcess.running

  property double _offerTime: 0
  property var _queue: []
  property string _actionDone: ""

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
    if (overviewProcess.running) {
      refreshAgain.restart()
      return
    }
    overviewProcess.command = Model.cli(socket, ["overview"], true)
    overviewProcess.running = true
  }

  // run executes one hlekkrctl command; done is shown when it succeeds.
  function run(args, done) {
    _queue = _queue.concat([{ args: args, done: done || t("done", "Done") }])
    _next()
  }

  function _next() {
    if (actionProcess.running || _queue.length === 0) return
    var job = _queue[0]
    _queue = _queue.slice(1)
    _actionDone = job.done
    lastError = ""
    actionProcess.command = Model.cli(socket, job.args, false)
    actionProcess.running = true
  }

  // pair shows a code for a new device, with the folders it is given.
  function pair(untrusted, folderIds) {
    if (pairProcess.running) return
    offer = null
    lastError = ""
    pairProcess.command = Model.cli(socket, Model.pairArgs(untrusted, folderIds || []), true)
    pairProcess.running = true
  }

  // adopt takes in a device without a screen from the string it shows;
  // false if the text is not such a string.
  function adopt(text, untrusted, folderIds) {
    var args = Model.adoptArgs(text, untrusted, folderIds || [])
    if (!args) return false
    run(args, t("done", "Done"))
    return true
  }

  // createFolder returns the new folder's ID.
  function createFolder(path, label, type, deviceIds) {
    if (String(path || "").trim() === "") return ""
    var args = Model.addFolderArgs(path, label, type, deviceIds, Model.randomTail())
    run(args, t("done", "Done"))
    return args[2]
  }

  function share(folderId, deviceId) {
    run(["folder", "share", folderId, deviceId], t("done", "Done"))
  }

  function unshare(folderId, deviceId) {
    run(["folder", "unshare", folderId, deviceId], t("done", "Done"))
  }

  function removeFolder(folderId) {
    run(["folder", "remove", folderId], t("done", "Done"))
  }

  function revoke(deviceId) {
    run(["device", "remove", deviceId], t("done", "Done"))
  }

  function cancelPairing() {
    if (offer) run(["pair", "cancel"], t("done", "Done"))
    offer = null
  }

  function addFolder(path) {
    createFolder(path, "", "sendreceive", [])
  }

  function acceptOffered(folder, path) {
    var p = String(path || "").trim()
    if (!folder || p === "") return
    run(["folder", "add", folder.id, p], t("done", "Done"))
  }

  // ignoreOffered stops proposing a folder here; adding it accepts it still.
  function ignoreOffered(folder) {
    if (!folder) return
    run(["folder", "ignore", folder.id], t("offered.ignored", "No longer proposed"))
  }

  function setPaused(folder, paused) {
    run(["folder", paused ? "pause" : "resume", folder.id], t("done", "Done"))
  }

  function openFolder(folder) {
    if (folder && folder.path) Qt.openUrlExternally("file://" + encodeURI(String(folder.path)))
  }

  function copy(text) {
    Quickshell.execDetached(["wl-copy", "--", String(text)])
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

  Timer {
    // Periodic refresh; faster while the panel is open so progress moves.
    interval: root.panelOpen ? 2000 : root.refreshIntervalSec * 1000
    repeat: true
    running: true
    triggeredOnStart: true
    onTriggered: root.refresh()
  }

  Timer {
    id: refreshAgain
    interval: 300
    onTriggered: root.refresh()
  }

  Timer {
    id: actionStatusTimer
    interval: 2500
    onTriggered: root.actionStatus = ""
  }

  Process {
    id: overviewProcess
    stdout: StdioCollector { id: overviewOut; waitForEnd: true }
    onExited: function(exitCode) {
      var parsed = Model.parseOverview(exitCode === 0 ? overviewOut.text : "")
      root.online = parsed.ok
      if (parsed.ok) root.overview = parsed.overview
      root.loaded = true
      // The follower stops with the daemon; start it again when it is back.
      if (parsed.ok && !events.running) events.running = true
    }
  }

  // Every event the daemon publishes may change the overview: refresh
  // shortly after, once per burst.
  Process {
    id: events
    command: Model.cli(root.socket, ["events", "--follow"], true)
    running: false
    stdout: SplitParser {
      onRead: function(line) {
        var e = null
        try { e = JSON.parse(line) } catch (x) {}
        // The device that scanned the code is in: the code is spent.
        if (e && e.type === "device-paired" && root.offer && Date.parse(e.time) >= root._offerTime) {
          root.offer = null
          root.actionStatus = root.t("pair.done").replace("%1", e.name || "")
          actionStatusTimer.restart()
        }
        refreshAgain.restart()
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
    id: actionProcess
    stdout: StdioCollector { id: actionOut; waitForEnd: true }
    stderr: StdioCollector { id: actionErr; waitForEnd: true }
    onExited: function(exitCode) {
      if (exitCode === 0) {
        root.actionStatus = root._actionDone
        actionStatusTimer.restart()
      } else {
        root.lastError = Model.errorText(actionErr.text, actionOut.text) || root.t("error.daemon")
      }
      root.refresh()
      Qt.callLater(root._next)
    }
  }

  Process {
    id: pairProcess
    stdout: StdioCollector { id: pairOut; waitForEnd: true }
    stderr: StdioCollector { id: pairErr; waitForEnd: true }
    onExited: function(exitCode) {
      var parsed = exitCode === 0 ? Model.parseOffer(pairOut.text) : null
      if (parsed && parsed.ok) {
        root._offerTime = Date.now() - 1000
        root.offer = parsed
      }
      else root.lastError = Model.errorText(pairErr.text, pairOut.text) || root.t("error.daemon")
    }
  }
}
