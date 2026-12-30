import QtQuick

// The panel's own texts, in French (QML_XHR_ALLOW_FILE_READ).
QtObject {
  property url directory
  readonly property var strings: {
    var request = new XMLHttpRequest()
    request.open("GET", directory + "/fr.json", false)
    request.send()
    return JSON.parse(request.responseText)
  }

  function t(key, fallback) { return strings[key] || fallback || key }
  function tn(key, count) { return strings[key][count < 2 ? "one" : "other"] }
}
