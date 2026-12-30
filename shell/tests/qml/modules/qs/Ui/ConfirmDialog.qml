import QtQuick

Item {
  id: dialog
  property bool opened: false
  property string message: ""
  property string cancelText: ""
  property string confirmText: ""
  property int selectedIndex: 1
  property color background: "white"
  property color foreground: "black"
  property string fontFamily: ""
  signal canceled()
  signal confirmed()

  function handleKey(event) {
    if (!opened) return false
    if (event.key === Qt.Key_Escape) canceled()
    else if (event.key === Qt.Key_Tab) selectedIndex = 1 - selectedIndex
    else if (event.key !== Qt.Key_Return) return false
    else if (selectedIndex === 0) canceled()
    else confirmed()
    return true
  }

  visible: opened

  Rectangle {
    anchors.fill: parent
    MouseArea { anchors.fill: parent; onClicked: dialog.canceled() }
    Column {
      width: parent.width
      anchors.verticalCenter: parent.verticalCenter
      Text { width: parent.width; text: dialog.message; wrapMode: Text.Wrap }
      Control { text: dialog.cancelText; onClicked: dialog.canceled() }
      Control { text: dialog.confirmText; onClicked: dialog.confirmed() }
    }
  }
}
