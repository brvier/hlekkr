import QtQuick

// The command a form sends. The form stays as it was typed until the daemon
// has accepted it (accepted); what the daemon refuses is kept here (error),
// to be shown next to it.
QtObject {
  id: submission

  required property Service service
  // What it asks for, to say so if it is gone before the reply.
  required property string name

  property string error: ""
  // The number of the call whose reply is awaited, 0 without one.
  property int call: 0
  readonly property bool waiting: call !== 0

  signal accepted(string reply)

  function send(args, json, input) {
    error = ""
    call = service.call(args, json, input)
  }

  // Gone before the reply: what becomes of it is said all the same.
  Component.onDestruction: if (waiting) service.announce(call, { name: name })

  readonly property Connections replies: Connections {
    target: submission.service

    function onReplied(id, ok, reply, error) {
      if (id !== submission.call) return
      submission.call = 0
      if (ok) submission.accepted(reply)
      else submission.error = error
    }
  }
}
