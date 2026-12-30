import QtQuick
import Quickshell.Io
import "../.." as Plugin

Stage {
  id: stage
  name: "Manager"

  Component { id: window; Plugin.Manager {} }

  function open() {
    subject = createTemporaryObject(window, stage)
    subject.open("{}")
    tryRead("Documents")
  }

  // The place typed for an offered folder is where it goes: next to what the
  // daemon would suggest, there may be files that would be shared.
  function test_typedPathStays() {
    offer("photos", "Photos")
    open()
    click("Photos")
    compare(field().text, "~/Photos")
    type(field(), "/mnt/photos")
    for (var i = 0; i < 3; i++) {
      reread()
      compare(field().text, "/mnt/photos")
    }
    // The device that offers it goes away for a moment, then the daemon.
    var offered = world.status.offered
    world.status.offered = []
    reread()
    world.status.offered = offered
    reread()
    compare(field().text, "/mnt/photos")
    stop()
    tryRead("Démon arrêté")
    daemon = "up"
    tryRead("Documents")
    compare(field().text, "/mnt/photos")
    enter(field())
    tryVerify(function() { return Programs.asked(["folder", "add", "photos", "/mnt/photos"]).length === 1 })
  }

  // What is typed for one folder does not stay for the next.
  function test_eachOfferHasItsPlace() {
    offer("photos", "Photos")
    offer("music", "Musique")
    open()
    click("Photos")
    type(field(), "/mnt/photos")
    click("Musique")
    compare(field().text, "~/Musique")
  }

  function test_emptyPathSendsNothing() {
    offer("photos", "Photos")
    open()
    click("Photos")
    type(field(), "")
    keyClick(Qt.Key_Return)
    wait(50)
    compare(Programs.asked(["folder"]).length, 0)
    verify(field())
  }

  // A refusal is shown next to the form, which keeps what was typed; the
  // window goes to the new folder once it is accepted.
  function test_refusedFolderKeepsTheForm() {
    open()
    click("Nouveau dossier")
    type(field(0), "/home/me/Documents/x")
    type(field(1), "Mon dossier")
    replies = { folder: { code: 1, err: "erreur : path overlaps folder docs" } }
    click("Créer le dossier")
    tryRead("path overlaps folder docs")
    compare(field(0).text, "/home/me/Documents/x")
    compare(field(1).text, "Mon dossier")
    // The same entry again: the form is still the same.
    click("Nouveau dossier")
    compare(field(0).text, "/home/me/Documents/x")

    replies = {}
    type(field(0), "/home/me/x")
    click("Créer le dossier")
    tryRead("Il n'existe plus, ou pas encore")
    compare(Programs.asked(["folder", "add", "Mon dossier", "/home/me/x"]).length, 1)
  }

  function test_deletionsAreAskedFirst() {
    world.folders[0].pendingDeletions = 12
    open()
    click("Documents")
    click("Confirmer les suppressions")
    tryRead("Appliquer les 12 suppressions en attente dans « Documents »")
    compare(Programs.asked(["confirm-deletions"]).length, 0)
    click("Annuler")
    compare(Programs.asked(["confirm-deletions"]).length, 0)
    click("Confirmer les suppressions")
    click("Appliquer")
    tryVerify(function() { return Programs.asked(["confirm-deletions"]).length === 1 })
    compare(Programs.asked(["confirm-deletions"])[0].slice(1), ["confirm-deletions", "docs", "--count", "12"])
  }

  // Out of the group, this computer only takes a device off its own list.
  function test_removalForThisOneOnly() {
    var everywhere = "le retire chez tous vos appareils"
    open()
    click("xps")
    tryRead(everywhere)
    world.status.problems = [{ level: "warning", kind: "self-revoked", device: "PIXELAA", message: "revoked", action: "dismiss" }]
    reread()
    verify(reads("ne fait plus partie du groupe") && !reads(everywhere))
    click("Retirer d'ici")
    tryRead("Retirer « xps » d'ici ? Cet ordinateur ne fait plus partie du groupe")
    click("Retirer")
    tryVerify(function() { return Programs.asked(["device", "remove", "XPSBBBB"]).length === 1 })
  }

  // The keyboard belongs to the question, not to the field under it.
  function test_enterAnswersTheQuestionOnly() {
    offer("photos", "Photos")
    open()
    click("Photos")
    type(field(), "/mnt/photos")
    click("Ne pas synchroniser ici")
    tryRead("Ne plus proposer")
    keyClick(Qt.Key_Return)
    tryVerify(function() { return !reads("Ne plus proposer") })
    wait(50)
    compare(Programs.asked(["folder"]).length, 0)
    keyClick(Qt.Key_Escape)
    tryVerify(function() { return !subject.opened })
  }

  // There may be thousands of files in error or in conflict: some are shown,
  // and how many others there are.
  function test_longListsAreCut() {
    for (var i = 0; i < 200; i++) {
      world.folders[0].conflicts.push("a" + i + ".conflict-XPSBBBB-20260101-000000.txt")
      world.folders[0].errors.push({ name: "b" + i + ".txt", message: "permission denied" })
    }
    open()
    click("Documents")
    tryRead("a0.conflict")
    compare(controls("Garder l'original").length, 20)
    verify(reads("et 180 autres"))
    compare(texts().filter(function(text) { return text === "permission denied" }).length, 20)
  }

  // What is changed in a receive-only folder stays there: it is up to date, and
  // its view says how many changes there are, and why they are not sent.
  function test_changesThatAreNotSent() {
    var why = "ce qui change ici n'est pas envoyé"
    world.folders[0].type = "receiveonly"
    open()
    click("Documents")
    tryRead("réception seule")
    verify(!reads("non envoyé") && !reads(why))
    world.folders[0].receiveOnlyChanges = 3
    reread()
    compare(texts().filter(function(text) { return text.indexOf("à jour · 3 changements non envoyés · ") >= 0 }).length, 2)
    verify(reads(why))
  }

  function test_conflictNamedLikeAnOption() {
    world.folders[0].conflicts = ["-a.conflict-XPSBBBB-20260101-000000.txt"]
    open()
    click("Documents")
    click("Garder l'original")
    tryVerify(function() { return Programs.asked(["resolve"]).length === 1 })
    compare(Programs.asked(["resolve"])[0].slice(1), ["resolve", "docs", "--keep", "original", "--", world.folders[0].conflicts[0]])
  }

  // Of a file that was deleted since, there is only the copy to keep.
  function test_conflictWithoutItsFile() {
    var alone = "note.conflict-XPSBBBB-20260101-000000.txt"
    world.folders[0].conflicts = [alone, "report.conflict-XPSBBBB-20260101-000000.txt"]
    world.folders[0].originalsGone = [alone]
    open()
    click("Documents")
    tryRead("report.conflict")
    compare(["Garder l'original", "Garder la copie en conflit", "Garder les deux"].map(function(name) { return controls(name).length }), [1, 2, 1])
    compare(texts().filter(function(text) { return text.indexOf("il n'en reste que cette copie") >= 0 }).length, 1)
    click("Garder la copie en conflit") // the first one
    tryVerify(function() { return Programs.asked(["resolve"]).length === 1 })
    compare(Programs.asked(["resolve"])[0].slice(1), ["resolve", "docs", "--keep", "conflict", "--", alone])
  }

  function test_codeGoesOutOfSight_data() {
    return [
      { tag: "window closed", leave: function() { subject.close() } },
      { tag: "another view", leave: function() { click("Documents") } },
      { tag: "plugin taken away", leave: function() { subject.destroy() } },
      { tag: "before the reply", early: true, leave: function() { subject.close() } },
      { tag: "taken away before the reply", early: true, gone: true, leave: function() { subject.destroy() } }
    ]
  }

  // A code opens the group to whoever has it: none is valid out of sight.
  function test_codeGoesOutOfSight(row) {
    if (row.early) replies = { pair: null }
    open()
    click("Ajouter un appareil")
    click("Afficher le code")
    if (row.early) tryVerify(function() { return Programs.waiting(["pair"]) })
    else tryRead(payload)
    compare(Programs.asked(["pair", "cancel"]).length, 0)
    row.leave()
    if (row.early && !row.gone) {
      replies = {}
      Programs.end(Programs.waiting(["pair"]), { out: JSON.stringify(code(300)) })
    }
    tryVerify(function() { return Programs.asked(["pair", "cancel"]).length > 0 })
  }

  // What a code gives is chosen before it is shown.
  function test_codeHidesTheChoices() {
    open()
    click("Ajouter un appareil")
    verify(reads("Nœud non fiable"))
    click("Afficher le code")
    tryRead(payload)
    verify(!reads("Nœud non fiable"))
    verify(!reads("Adopter"))
    click("Annuler")
    tryRead("Nœud non fiable")
  }

  // The arguments of a program can be read by every user of the computer.
  function test_copiedCodeIsNotAnArgument() {
    replies = { "wl-copy": null }
    open()
    click("Ajouter un appareil")
    click("Afficher le code")
    click("Copier")
    tryVerify(function() { return Programs.waiting(["wl-copy"]) })
    compare(Programs.waiting(["wl-copy"]).input, payload)
    verify(Programs.lines.every(function(words) { return words.join(" ").indexOf("SECRET") < 0 }))
    verify(!reads("Copié"))
    Programs.end(Programs.waiting(["wl-copy"]), {})
    tryRead("Copié")
    click("Copier")
    tryVerify(function() { return Programs.waiting(["wl-copy"]) })
    Programs.end(Programs.waiting(["wl-copy"]), { code: 1 })
    tryRead("Copie impossible")
    verify(!reads("Copié"))
  }

  // Looking for a device can take a minute: it is said, nothing else can be
  // asked, and the text is there to try again.
  function test_adoptionTakesTime() {
    replies = { adopt: null }
    open()
    click("Ajouter un appareil")
    type(field(), "hlekkr://join?a=1")
    click("Adopter")
    tryRead("cela peut prendre une minute")
    tryRead("En cours")
    compare(field().text, "hlekkr://join?a=1")
    verify(!controls("Afficher le code")[0].enabled)
    // Whoever reads the text can adopt the device first, and every user of the
    // computer reads the arguments of a command.
    compare(Programs.waiting(["adopt"]).command, ["hlekkrctl", "--json", "adopt", "-"])
    compare(Programs.waiting(["adopt"]).input, "hlekkr://join?a=1\n")
    Programs.end(Programs.waiting(["adopt"]), { code: 1, err: "erreur : no address of the device answered" })
    tryRead("no address of the device answered")
    compare(field().text, "hlekkr://join?a=1")
    click("Adopter")
    tryVerify(function() { return Programs.waiting(["adopt"]) })
    Programs.end(Programs.waiting(["adopt"]), { out: JSON.stringify({ device: "PIXCCCC", name: "pixel" }) })
    tryRead("pixel appairé")
    compare(field().text, "")
  }

  // The view is gone before the reply: the refusal is said all the same.
  function test_refusalAfterTheFormIsGone() {
    replies = { folder: null }
    open()
    click("Nouveau dossier")
    type(field(), "/home/me/x")
    click("Créer le dossier")
    tryVerify(function() { return Programs.waiting(["folder"]) })
    click("Documents")
    Programs.end(Programs.waiting(["folder"]), { code: 1, err: "erreur : path overlaps folder docs" })
    tryRead("path overlaps folder docs")
  }

  // The first click is already done with when the second one comes, on what has
  // moved there in the meantime.
  function test_doubleClickAsksOnce() {
    world.folders[0].conflicts = ["a.conflict-XPSBBBB-20260101-000000.txt"]
    open()
    click("Documents")
    var interval = Qt.styleHints.mouseDoubleClickInterval
    for (var tries = 1; tries <= 20; tries++) {
      click("Garder l'original")
      var since = Date.now()
      while (Programs.waiting(["resolve"])) wait(1)
      mouseClick(controls("Garder l'original")[0])
      // On a busy computer they can be too far apart to be a double click.
      if (Date.now() - since < interval / 2) return compare(Programs.asked(["resolve"]).length, tries)
      Programs.lines = Programs.asked(["resolve"]).slice(0, tries)
    }
    fail("two clicks were never close enough")
  }

  // The daemon takes connections and does not answer: said after a while,
  // and only for as long as it lasts.
  function test_stuckDaemonIsSaid() {
    open()
    service().readPatience = 300
    daemon = "stuck"
    tryRead("Le démon ne répond pas")
    verify(reads("systemctl --user restart"))
    daemon = "up"
    tryRead("Documents")
    verify(!reads("Le démon ne répond pas"))
  }

  // An action without an answer does not hold the next ones for ever.
  function test_actionWithoutAnAnswer() {
    open()
    service().actionPatience = 300
    replies = { rescan: null }
    click("Documents")
    click("Rescanner")
    tryRead("Rescanner · Documents : le démon n'a pas répondu")
    replies = {}
    click("Suspendre")
    tryVerify(function() { return Programs.asked(["pause"]).length === 1 })
    tryRead("Fait")
    verify(!reads("le démon n'a pas répondu"))
  }

  // An action that failed is said for as long as nobody has read it: its view
  // is gone, and nothing else tells that the device is still in the group.
  function test_failureStaysUntilRead() {
    open()
    click("xps")
    click("Retirer du groupe")
    stop()
    // Before the window has learned that the daemon is gone.
    click("Retirer")
    tryRead("xps n'a pas été retiré du groupe : impossible de joindre le démon")
    tryRead("Démon arrêté")
    daemon = "up"
    tryRead("À jour")
    reread()
    verify(reads("xps n'a pas été retiré du groupe"))
    click("Effacer")
    tryVerify(function() { return !reads("xps n'a pas été retiré du groupe") })

    // The same for a refusal, whatever becomes of the daemon.
    replies = { rescan: { code: 1, err: "erreur : folder docs is paused" } }
    click("Documents")
    click("Rescanner")
    tryRead("Rescanner · Documents : folder docs is paused")
    service().readPatience = 300
    daemon = "stuck"
    tryRead("Le démon ne répond pas")
    daemon = "up"
    tryRead("À jour")
    verify(reads("folder docs is paused"))
    // The next action has its own outcome.
    click("Suspendre")
    tryRead("Fait")
    verify(!reads("folder docs is paused"))
  }

  // An action cut in the middle may have been done: nothing says that it was
  // not.
  function test_actionCutInTheMiddle() {
    replies = { folder: unanswered("EOF") }
    open()
    click("Documents")
    click("Arrêter la synchronisation")
    click("Arrêter")
    tryRead("Arrêter la synchronisation · Documents : le démon n'a pas répondu. L'action a pu être faite quand même.")
    stop()
    tryRead("Démon arrêté")
    daemon = "up"
    click("Documents")
    daemon = "down"
    click("Arrêter la synchronisation")
    click("Arrêter")
    tryRead("La synchronisation de « Documents » n'a pas été arrêtée : impossible de joindre le démon")
  }

  // Leaving a view has its code cancelled, which nobody asked for by name: what
  // had failed before is still on show.
  function test_cancellingACodeHidesNoFailure() {
    replies = { "wl-copy": { code: 1 } }
    open()
    click("Ajouter un appareil")
    click("Afficher le code")
    click("Copier")
    tryRead("Copie impossible")
    click("Documents")
    tryVerify(function() { return Programs.asked(["pair", "cancel"]).length === 1 })
    tryVerify(function() { return !service().working }, 10000)
    verify(reads("Copie impossible"))
  }

  // A code goes with the daemon, which only keeps it in its memory: one that
  // could not be cancelled because the daemon had stopped is no failure.
  function test_codeOfAStoppedDaemon() {
    open()
    click("Ajouter un appareil")
    click("Afficher le code")
    tryRead(payload)
    daemon = "down"
    subject.close()
    tryVerify(function() { return Programs.asked(["pair", "cancel"]).length === 1 })
    tryVerify(function() { return !service().working }, 10000)
    compare(service().lastError, "")
    // One that the daemon refuses to cancel is one.
    daemon = "up"
    subject.open("{}")
    tryRead("Documents")
    click("Ajouter un appareil")
    click("Afficher le code")
    tryRead(payload)
    replies = { pair: { code: 1, err: "erreur : no space left on device" } }
    click("Annuler")
    tryRead("Annuler le code d'appairage : no space left on device")
  }
}
