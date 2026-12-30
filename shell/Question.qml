import QtQuick
import qs.Commons as Commons
import qs.Ui
import "Model.js" as Model

// The question asked before an action that is hard to undo; no is chosen at
// first. The keyboard is its own as long as it is there: the field under it
// would still take what is typed, Enter included.
ConfirmDialog {
  id: question

  required property Service service
  // What has the keyboard otherwise.
  required property Item keyboard
  property var action: null

  function ask(message, confirmText, action) {
    question.message = message
    question.confirmText = confirmText
    question.action = action
    selectedIndex = 0
    opened = true
  }

  // askDeletions asks with the number of files, which the daemon then holds
  // to: it refuses when more of them wait by the time of the answer.
  function askDeletions(folderId) {
    var folder = Model.byId(service.overview.folders, folderId)
    var count = folder ? folder.pendingDeletions || 0 : 0
    // Done in the meantime: there is nothing left to ask.
    if (count === 0) return service.refresh()
    var name = Model.folderTitle(folder)
    ask(Model.fill(service.strings.tn("manager.deletionsConfirm", count), Commons.I18n.formatNumber(count), name),
      service.t("manager.deletionsButton"), function() {
        service.run(Model.deletionsArgs(folderId, count), { name: Model.named(service.t("action.confirmDeletions"), name) })
      })
  }

  // askGiveUp asks before a restoration waits no more for the node that a
  // problem names: the files that it alone keeps are lost to it.
  function askGiveUp(problem) {
    var name = Model.deviceName(problem.device, service.overview.devices)
    var button = service.t("action.giveUpNode")
    ask(Model.fill(service.t("manager.giveUpConfirm"), name), button, function() {
      service.run(Model.giveUpArgs(problem), { name: Model.named(button, name), done: Model.fill(service.t("manager.givenUp"), name) })
    })
  }

  cancelText: service.t("pair.cancel")
  onCanceled: opened = false
  onConfirmed: {
    opened = false
    action()
  }
  onOpenedChanged: {
    if (opened) return forceActiveFocus()
    focus = false
    keyboard.forceActiveFocus()
  }
  Keys.onPressed: function(event) {
    handleKey(event)
    event.accepted = true
  }
}
