import QtQuick
import QtTest
import Quickshell.Io

// Stage plays, for a window of the panel, the command-line client behind it
// and the person in front of it.
TestCase {
  id: stage

  // The window under test.
  property Item subject: null

  // What the overview says, whether the daemon is "up", "down" or "stuck", and
  // what a command gives when it is not a success: { code, out, err }, or null
  // when it does not end, by the command's first word.
  property var world: ({})
  property string daemon: "up"
  property var replies: ({})
  readonly property string payload: "hlekkr://pair?token=SECRET"

  width: 1000
  height: 2400
  visible: true
  when: windowShown

  function init() {
    Programs.reset()
    Programs.answer = answer
    daemon = "up"
    replies = {}
    world = {
      status: { name: "x13", deviceId: "X13AAAA", state: "idle", problems: [], offered: [] },
      folders: [{ id: "docs", label: "Documents", path: "/home/me/Documents", type: "sendreceive", state: "idle",
        devices: ["XPSBBBB"], localFiles: 3, localBytes: 10, conflicts: [], errors: [] }],
      devices: [{ id: "XPSBBBB", name: "xps", connected: true, trust: "trusted" }]
    }
  }

  function answer(words) {
    if (words[0] === "sh") return {}
    var command = words[0] === "hlekkrctl" ? words.filter(function(word) { return word !== "--json" })[1] : words[0]
    if (words[0] === "hlekkrctl" && daemon === "stuck") return null
    if (words[0] === "hlekkrctl" && daemon === "down") return unanswered("dial unix /run/hlekkr.sock: connect: connection refused")
    if (command === "events") return null
    if (command === "overview") return { out: JSON.stringify(world) }
    if (command in replies) return replies[command]
    return command === "pair" && words.indexOf("cancel") < 0 ? { out: JSON.stringify(code(300)) } : {}
  }

  // code is what the client gives for a pairing, valid for some seconds.
  function code(seconds) {
    return { payload: payload, expires: new Date(Date.now() + 1000 * seconds).toISOString(), qr: { size: 2, rows: ["10", "01"] } }
  }

  // unanswered is a command that got no answer, and what the system says of it.
  function unanswered(why) {
    return { code: 1, err: "erreur : daemon not reachable on /run/hlekkr.sock: Get \"http://local/devices\": " + why }
  }

  function stop() {
    daemon = "down"
    Programs.end(Programs.waiting(["events"]), {})
  }

  function publish(event) { Programs.waiting(["events"]).stdout.read(JSON.stringify(event)) }

  // offer has another device propose a folder.
  function offer(id, label) {
    world.status.offered = world.status.offered.concat([{ id: id, label: label, device: "XPSBBBB" }])
  }

  // service is what talks to the daemon in the window under test.
  function service() { return seen(subject).filter(function(item) { return "syncState" in item })[0] }

  // reread has the window read what the daemon says now, which is never twice
  // the same.
  function reread() {
    var files = ++world.folders[0].localFiles
    service().refresh()
    tryVerify(function() { return service().overview.folders[0].localFiles === files }, 10000)
    wait(0)
  }

  // ---------------------------------------------------------- the person

  // seen lists what is on show under an item, itself included.
  function seen(item) {
    if (!item || !item.visible) return []
    var all = [item]
    for (var i = 0; i < item.children.length; i++) all = all.concat(seen(item.children[i]))
    return all
  }

  function texts() {
    return seen(subject).map(function(item) { return [item.text, item.label, item.message].filter(Boolean).join(" ") })
      .filter(function(text) { return text !== "" })
  }

  function reads(text) { return texts().some(function(other) { return other.indexOf(text) >= 0 }) }

  function tryRead(text) { tryVerify(function() { return reads(text) }, 10000, "« " + text + " » is not on show") }

  // controls finds what can be clicked, by its text, its tooltip or its title.
  function controls(name) {
    return seen(subject).filter(function(item) {
      return typeof item.clicked === "function" && [item.text, item.tooltipText, item.title, item.label].indexOf(name) >= 0
    })
  }

  // settled is false while something has still to be put where it goes: what
  // has just been made is only laid out for the next frame.
  function settled() { return !isPolishScheduled(stage.Window.window) }

  function ready(name) {
    tryVerify(function() { return settled() && controls(name).length > 0 && controls(name)[0].enabled }, 10000,
      "« " + name + " » cannot be clicked")
  }

  function click(name) {
    ready(name)
    mouseClick(controls(name)[0])
  }

  function field(index) {
    return seen(subject).filter(function(item) { return "placeholderText" in item })[index || 0]
  }

  function reach(target) {
    tryVerify(settled, 10000)
    mouseClick(target)
    tryCompare(target, "activeFocus", true)
  }

  // enter sends the form of a field, from the keyboard.
  function enter(target) {
    reach(target)
    keyClick(Qt.Key_Return)
  }

  // type replaces what a field holds, key by key.
  function type(target, text) {
    reach(target)
    target.selectAll()
    keyClick(Qt.Key_Delete)
    for (var i = 0; i < text.length; i++) keyClick(text.charAt(i))
    compare(target.text, text)
  }
}
