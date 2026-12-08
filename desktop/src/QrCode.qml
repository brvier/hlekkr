import QtQuick

// A pairing QR code, one rectangle per dark module as in the panel: sharp at
// any size. Never mirrored, which would make it unreadable.
Rectangle {
    id: qr

    // offer: Model.parseOffer's result (size, and rows of "0" and "1").
    property var offer: null
    property real side: 264
    property bool faded: false

    readonly property int size: offer ? offer.size : 0
    readonly property int moduleSize: size > 0 ? Math.max(3, Math.floor(side / size)) : 0

    implicitWidth: size * moduleSize
    implicitHeight: implicitWidth
    color: "white"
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
                color: qr.offer && qr.offer.rows[Math.floor(index / qr.size)].charAt(index % qr.size) === "1"
                    ? "#111111" : "transparent"
            }
        }
    }
}
