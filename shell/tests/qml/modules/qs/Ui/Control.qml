import QtQuick

// Everything that is clicked: a button, an icon, a switch.
Rectangle {
  id: control

  property string text: ""
  property string iconText: ""
  property string tooltipText: ""
  property string label: ""
  property string description: ""
  property string labelText: ""
  property bool checked: false
  property bool active: false
  property bool dimmed: false
  property bool bordered: false
  property real textRotation: 0
  property color foreground: "black"
  property color hoverColor: "black"
  property string fontFamily: ""
  property QtObject bar: null

  signal clicked()
  signal pressed(int button)

  implicitWidth: 24 + 8 * (text.length + label.length)
  implicitHeight: 24

  MouseArea {
    anchors.fill: parent
    onClicked: function(mouse) {
      control.pressed(mouse.button)
      control.clicked()
    }
  }
}
