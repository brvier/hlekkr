import QtQuick
import Quickshell.Io
import "../.." as Plugin

Stage {
  id: stage
  name: "Panel"

  Component { id: panel; Plugin.Panel {} }

  function open() {
    subject = createTemporaryObject(panel, stage)
    subject.open()
    tryRead("Documents")
  }

  function test_typedPathStays() {
    offer("photos", "Photos")
    open()
    compare(field().text, "~/Photos")
    type(field(), "/mnt/photos")
    reread()
    compare(field().text, "/mnt/photos")
    // Another folder comes: the rows are made anew.
    offer("music", "Musique")
    reread()
    tryRead("Musique")
    compare(field(0).text, "/mnt/photos")
    compare(field(1).text, "~/Musique")
    enter(field(0))
    tryVerify(function() { return Programs.asked(["folder", "add", "photos", "/mnt/photos"]).length === 1 })
  }

  function test_refusedPathStays() {
    replies = { folder: { code: 1, err: "erreur : path overlaps folder docs" } }
    open()
    type(field(), "/home/me/Documents/x")
    click("Ajouter un dossier")
    tryRead("path overlaps folder docs")
    compare(field().text, "/home/me/Documents/x")
    replies = {}
    click("Ajouter un dossier")
    tryCompare(field(), "text", "")
    tryVerify(function() { return !reads("path overlaps folder docs") })
  }

  function test_changesThatAreNotSent() {
    world.folders[0].type = "receiveonly"
    world.folders[0].receiveOnlyChanges = 1
    open()
    verify(reads("à jour · 1 changement non envoyé · "))
  }

  function test_deletionsAreAskedFirst() {
    world.folders[0].pendingDeletions = 12
    world.status.problems = [{ level: "error", kind: "mass-deletion", folder: "docs", action: "confirm-deletions", message: "" }]
    open()
    click("Confirmer les suppressions")
    tryRead("Appliquer les 12 suppressions en attente dans « Documents »")
    // No is chosen at first, and the keyboard goes back to the panel.
    keyClick(Qt.Key_Return)
    tryVerify(function() { return !reads("Appliquer") })
    compare(Programs.asked(["confirm-deletions"]).length, 0)
    click("Confirmer les suppressions")
    click("Appliquer")
    tryVerify(function() { return Programs.asked(["confirm-deletions"]).length === 1 })
    compare(Programs.asked(["confirm-deletions"])[0].slice(1), ["confirm-deletions", "docs", "--count", "12"])
    keyClick(Qt.Key_Escape)
    verify(!subject.opened)
  }

  // The client refuses in front of a daemon that would apply all that waits,
  // whatever the number: that is shown.
  function test_deletionsWaitForANewerDaemon() {
    world.folders[0].pendingDeletions = 12
    world.status.problems = [{ level: "error", kind: "mass-deletion", folder: "docs", action: "confirm-deletions", message: "" }]
    var refusal = "Le démon en cours est plus ancien que cette commande : redémarrez-le, puis recommencez."
    replies = { "confirm-deletions": { code: 1, err: "erreur : " + refusal } }
    open()
    click("Confirmer les suppressions")
    click("Appliquer")
    tryRead("Confirmer les suppressions · Documents : " + refusal)
    reread()
    verify(reads(refusal))
  }

  // The daemon only keeps its codes in its memory: one that it gave before it
  // started again opens nothing any more, and goes without a cancellation,
  // which would reach the codes of other programs.
  function test_codeIsForgottenWithItsDaemon() {
    var lost = "Le démon a redémarré : le code d'avant ne vaut plus rien. Affichez-en un autre."
    // The clock was set back since: that is no reason to forget a code.
    world.status.started = new Date(Date.now() + 3600000).toISOString()
    open()
    click("Appairer un appareil")
    tryRead(payload)
    // Its events may end while it goes on: a code that is still good does not
    // go out of sight.
    Programs.end(Programs.waiting(["events"]), {})
    reread()
    tryVerify(function() { return Programs.waiting(["events"]) })
    verify(reads(payload))

    world.status.started = new Date(Date.now() + 1).toISOString()
    reread()
    verify(!reads(payload))
    verify(reads(lost))

    // This one comes from a daemon that had started again before.
    world.status.started = new Date().toISOString()
    click("Appairer un appareil")
    tryRead(payload)
    verify(!reads(lost))
    compare(Programs.asked(["pair", "cancel"]).length, 0)
    reread()
    verify(reads(payload))
    keyClick(Qt.Key_Escape)
    tryVerify(function() { return Programs.asked(["pair", "cancel"]).length === 1 })
  }

  // The files that a node alone keeps go with it: that is asked first, and not
  // offered for what another device waits for.
  function test_givingUpANodeIsAskedFirst() {
    var button = "Ne plus attendre ce nœud"
    world.devices.push({ id: "VPSDDDD", name: "vps", connected: false, trust: "untrusted" })
    world.status.problems = [
      { level: "warning", kind: "restore-pending", device: "VPSDDDD", action: "give-up-node", message: "" },
      { level: "warning", kind: "restore-pending", device: "VPSDDDD", action: "give-up-node", message: "", source: "XPSBBBB", sourceName: "xps" }
    ]
    open()
    compare(controls(button).length, 1)
    click(button)
    tryRead("Ne plus attendre vps ? Les fichiers que lui seul garde ne reviendront pas : il faudra présenter de nouveau la fiche de secours.")
    // No is chosen at first.
    keyClick(Qt.Key_Return)
    tryVerify(function() { return !reads("Ne plus attendre vps") })
    compare(Programs.asked(["dismiss"]).length, 0)

    replies = { dismiss: { code: 1, err: "erreur : no space left on device" } }
    click(button)
    mouseClick(controls(button)[1])
    tryRead("Ne plus attendre ce nœud · vps : no space left on device")
    compare(Programs.asked(["dismiss"])[0].slice(1), ["dismiss", "restore-pending", "--device", "VPSDDDD"])
    replies = {}
    click(button)
    mouseClick(controls(button)[1])
    tryRead("vps n'est plus attendu.")
  }

  // There may be thousands of problems of one kind: some are shown, how many
  // others there are, and the problems of the other kinds.
  function test_longListIsCut() {
    for (var i = 0; i < 200; i++)
      world.status.problems.push({ level: "error", kind: "file-error", folder: "docs", name: "b" + i + ".txt", message: "permission denied" })
    world.status.problems.push({ level: "warning", kind: "stale-device", device: "XPSBBBB", message: "" })
    open()
    tryRead("docs/b0.txt")
    verify(reads("et 180 autres"))
    verify(reads("Appareil non vu depuis longtemps"))
    compare(texts().filter(function(text) { return text === "permission denied" }).length, 20)
  }

  function test_codeGoesWithThePanel_data() {
    return [{ tag: "on show" }, { tag: "before the reply", early: true }, { tag: "copied", copied: true }]
  }

  // Closed, the panel shows no code: it is cancelled. One that was copied is
  // about to be pasted, which is what closes the panel.
  function test_codeGoesWithThePanel(row) {
    if (row.early) replies = { pair: null }
    open()
    click("Appairer un appareil")
    if (row.early) tryVerify(function() { return Programs.waiting(["pair"]) })
    else tryRead(payload)
    if (row.copied) click("Copier")
    subject.close()
    if (row.early) {
      replies = {}
      Programs.end(Programs.waiting(["pair"]), { out: JSON.stringify(code(300)) })
    }
    if (!row.copied) return tryVerify(function() { return Programs.asked(["pair", "cancel"]).length === 1 })
    wait(100)
    compare(Programs.asked(["pair", "cancel"]).length, 0)
    subject.open()
    tryRead(payload)
  }

  // One code at a time: the one before is cancelled first.
  function test_newCodeCancelsTheOneBefore() {
    open()
    click("Appairer un appareil")
    tryRead(payload)
    tryVerify(function() { return controls("Appairer un appareil").length === 0 })
    // The key does nothing while something is asked.
    tryVerify(function() {
      keyClick("p")
      return Programs.asked(["pair"]).length > 1
    }, 10000)
    tryVerify(function() { return Programs.asked(["pair"]).length === 3 })
    verify(Programs.asked(["pair"])[1].indexOf("cancel") >= 0)
    verify(Programs.asked(["pair"])[2].indexOf("cancel") < 0)
  }

  // The device that has the code is in: it is said, and the code is not
  // cancelled, which would reach those of the other programs.
  function test_usedCode() {
    open()
    publish({ type: "device-paired", name: "ancien", time: "2026-01-01T00:00:00Z" })
    click("Appairer un appareil")
    tryRead(payload)
    publish({ type: "device-paired", name: "ancien", time: "2026-01-01T00:00:00Z" })
    verify(reads(payload))
    // Even while something else takes its time.
    tryVerify(function() { return !service().working }, 10000)
    service().slow = true
    publish({ type: "device-paired", name: "pix\nel", time: new Date(Date.now() + 1000).toISOString() })
    tryRead("pix el appairé")
    verify(!reads(payload))
    subject.close()
    wait(100)
    compare(Programs.asked(["pair", "cancel"]).length, 0)
  }

  // Events that follow each other without a pause do not put off the reading
  // of what they change, and do not have it read at each of them either.
  function test_eventsWithoutAPause() {
    open()
    subject.close()
    tryVerify(function() { return !Programs.waiting(["overview"]) })
    var before = Programs.asked(["overview"]).length
    var since = Date.now()
    while (Programs.asked(["overview"]).length < before + 3 && Date.now() - since < 20000) {
      publish({ type: "file-error", time: new Date().toISOString() })
      wait(20)
    }
    compare(Programs.asked(["overview"]).length, before + 3)
    verify(Date.now() - since > 2000)
  }
}
