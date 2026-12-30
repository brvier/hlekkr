import QtQuick

// As the real one behaves: running turns false when the program ends, after
// exited(); setting it to false stops the program.
QtObject {
  id: run

  property bool running: false
  property var command: []
  property bool stdinEnabled: false
  property QtObject stdout: null
  property QtObject stderr: null
  // What it was given on its standard input, and what it ends with: a signal
  // unless the test says otherwise.
  property string input: ""
  property int code: 15
  property int number: 0

  signal started()
  signal exited(int exitCode, int exitStatus)

  function write(text) { if (stdinEnabled) input += text }

  onRunningChanged: {
    if (running) {
      input = ""
      code = 15
      Programs.begin(run)
      started()
    } else {
      Programs.runs = Programs.runs.filter(function(other) { return other !== run })
      exited(code, 0)
    }
  }
}
