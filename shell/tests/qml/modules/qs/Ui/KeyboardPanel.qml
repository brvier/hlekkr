import QtQuick

// The content is made the first time the panel opens, and kept. The panel is
// as tall as its rows: a test does not have to scroll.
Item {
  id: panel
  property Item anchorItem: null
  property QtObject bar: null
  property var owner: null
  property bool open: false
  property Item focusTarget: null
  property real contentWidth: 0
  property real contentHeight: 0
  property Component content: null
  property bool requested: false
  readonly property Item loadedContent: loader.item
  readonly property real loadedContentHeight: loader.item ? loader.item.implicitHeight : 0

  function fittedContentWidth(width) { return width }
  function fittedContentHeight(height, most) { return height }

  onOpenChanged: if (open) requested = true
  y: 30
  width: contentWidth
  height: contentHeight
  visible: open
  Loader { id: loader; anchors.fill: parent; active: panel.requested; sourceComponent: panel.content }
}
