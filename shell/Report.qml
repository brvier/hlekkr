import QtQuick
import qs.Commons
import qs.Commons as Commons
import qs.Ui
import "Model.js" as Model

// What the last action gives: that it takes its time, a word when it is done,
// or why it failed, which stays until it is dismissed.
Item {
  id: report

  required property Service service
  property color foreground: Commons.Color.foreground
  property color dim: foreground
  property color urgent: Commons.Color.urgent
  property string fontFamily: Style.font.family

  readonly property bool failed: service.lastError !== ""

  visible: message.text !== ""
  implicitHeight: Math.max(message.implicitHeight, dismiss.visible ? dismiss.implicitHeight : 0)

  Text {
    id: message
    anchors.left: parent.left
    anchors.right: dismiss.visible ? dismiss.left : parent.right
    anchors.verticalCenter: parent.verticalCenter
    textFormat: Text.PlainText
    text: report.failed ? Model.clean(report.service.lastError)
      : report.service.actionStatus !== "" ? report.service.actionStatus
      : report.service.slow ? report.service.t("busy") : ""
    color: report.failed ? report.urgent : report.dim
    font.family: report.fontFamily
    font.pixelSize: Style.font.bodySmall
    wrapMode: Text.Wrap
  }

  PanelActionButton {
    id: dismiss
    anchors.right: parent.right
    anchors.verticalCenter: parent.verticalCenter
    visible: report.failed
    iconText: Model.GLYPHS.dismiss
    tooltipText: report.service.t("action.dismiss")
    foreground: report.foreground
    fontFamily: report.fontFamily
    onClicked: report.service.lastError = ""
  }
}
