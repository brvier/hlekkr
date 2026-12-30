import QtQml

// The request a form sends. The form stays as it was typed until the daemon
// has accepted it (accepted); what the daemon refuses is kept here (error),
// to be shown next to it.
QtObject {
    id: submission

    // What it asks for, to say so if it is gone before the reply.
    required property string name
    // What is said then of a success that gave something to see: it is lost.
    property string lost: ""

    property string error: ""
    // The number of the call whose reply is awaited, -1 without one.
    property int call: -1
    readonly property bool waiting: call >= 0

    signal accepted(var reply)

    function send(request) {
        error = ""
        call = daemon.call(request.method, request.path, request.body)
    }

    // Left before the reply: what becomes of it is said all the same.
    Component.onDestruction: if (waiting) daemon.announce(call, { name: name, done: strings.t("done"), lost: lost })

    readonly property Connections replies: Connections {
        target: daemon

        function onReplied(id, ok, reply, error) {
            if (id !== submission.call) return
            submission.call = -1
            if (ok) submission.accepted(reply)
            else submission.error = error
        }
    }
}
