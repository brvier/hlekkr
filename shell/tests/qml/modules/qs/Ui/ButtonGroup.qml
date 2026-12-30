import QtQuick

Row {
  id: group
  property var options: []
  property string value: ""
  property color foreground: "black"
  property color background: "white"
  property string fontFamily: ""
  signal changed(string value)

  Repeater {
    model: group.options
    Control {
      required property var modelData
      text: modelData.label
      checked: modelData.value === group.value
      onClicked: group.changed(modelData.value)
    }
  }
}
