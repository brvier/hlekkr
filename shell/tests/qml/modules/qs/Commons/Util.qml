pragma Singleton
import QtQuick

QtObject {
  function alpha(color, a) { return Qt.rgba(color.r, color.g, color.b, a) }
}
