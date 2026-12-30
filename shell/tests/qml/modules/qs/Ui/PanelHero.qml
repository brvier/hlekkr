import QtQuick

Column {
  property string title: ""
  property string meta: ""
  property color foreground: "black"
  property string fontFamily: ""
  property real iconOpacity: 1
  property Component iconComponent: null

  Loader { sourceComponent: parent.iconComponent }
  Text { text: parent.title }
  Text { text: parent.meta }
}
