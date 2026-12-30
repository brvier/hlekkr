import QtQuick

Item {
  signal closeRequested()
  signal tabRequested(int direction)
  signal textKey(string text, int modifiers)

  focus: true
  Keys.onPressed: function(event) {
    if (event.key === Qt.Key_Escape) closeRequested()
    else if (event.text.length === 1) textKey(event.text, event.modifiers)
  }
}
