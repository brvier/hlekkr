pragma Singleton
import QtQuick
import Quickshell.Io

QtObject {
  function execDetached(command) { Programs.lines.push(command) }
}
