import QtQuick
import qs.Commons

// A pairing QR code, one native rectangle per dark module as in the Wi-Fi QR
// panel: crisp at any scale. Never mirrored, which would make it unreadable.
Rectangle {
  id: qr

  // offer: Model.parseOffer's result (size and rows of "0"/"1").
  property var offer: null
  property real side: Style.space(260)
  property bool faded: false

  readonly property int size: offer ? offer.size : 0
  readonly property int moduleSize: size > 0 ? Math.max(3, Math.floor(side / size)) : 0

  width: size * moduleSize
  height: width
  color: "white"
  radius: Style.cornerRadius
  opacity: faded ? 0.15 : 1

  Grid {
    anchors.fill: parent
    columns: Math.max(1, qr.size)
    LayoutMirroring.enabled: false
    Repeater {
      model: qr.size * qr.size
      Rectangle {
        required property int index
        width: qr.moduleSize
        height: qr.moduleSize
        color: qr.offer && qr.offer.rows[Math.floor(index / qr.size)].charAt(index % qr.size) === "1" ? "#111111" : "transparent"
      }
    }
  }
}
