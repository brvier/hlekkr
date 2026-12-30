pragma Singleton
import QtQuick

QtObject {
  property int cornerRadius: 0
  property var font: ({ family: "sans-serif", caption: 10, bodySmall: 11, body: 12, title: 14, icon: 16, display: 24 })
  property var spacing: ({ rowPaddingX: 12 })
  function space(n) { return n }
}
