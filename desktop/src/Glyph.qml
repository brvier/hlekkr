import QtQuick
import QtQuick.Shapes
import "Icons.js" as Icons

// One of the application's icons (Icons.js), drawn as strokes so that it
// stays sharp at any size and takes any color.
Item {
    id: glyph

    property string name: ""
    property color color: "white"
    property real size: 20

    implicitWidth: size
    implicitHeight: size

    Shape {
        width: 24
        height: 24
        scale: glyph.size / 24
        transformOrigin: Item.TopLeft
        preferredRendererType: Shape.CurveRenderer

        ShapePath {
            strokeColor: glyph.color
            strokeWidth: 2
            fillColor: "transparent"
            capStyle: ShapePath.RoundCap
            joinStyle: ShapePath.RoundJoin
            PathSvg { path: Icons.PATHS[glyph.name] || "" }
        }
    }
}
