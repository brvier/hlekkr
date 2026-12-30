// The application's icons, as SVG paths on a 24-unit grid, drawn by Glyph.qml
// with 2-unit round strokes: the same family as the Android app's
// (android/.../ui/Icons.kt), and no icon font to install.

var PATHS = {
  folder: "M3.5 7 V18 A1.5 1.5 0 0 0 5 19.5 H19 A1.5 1.5 0 0 0 20.5 18 V9.5 A1.5 1.5 0 0 0 19 8 H12 L10 5.5 H5 A1.5 1.5 0 0 0 3.5 7 Z",
  offered: "M3.5 7 V18 A1.5 1.5 0 0 0 5 19.5 H19 A1.5 1.5 0 0 0 20.5 18 V9.5 A1.5 1.5 0 0 0 19 8 H12 L10 5.5 H5 A1.5 1.5 0 0 0 3.5 7 Z M12 11 V16.5 M9.25 13.75 H14.75",
  device: "M5 4.5 H19 A1.5 1.5 0 0 1 20.5 6 V14 A1.5 1.5 0 0 1 19 15.5 H5 A1.5 1.5 0 0 1 3.5 14 V6 A1.5 1.5 0 0 1 5 4.5 Z M12 15.5 V19.5 M8 19.5 H16",
  devices: "M4 4.5 H14 A1.5 1.5 0 0 1 15.5 6 V12 A1.5 1.5 0 0 1 14 13.5 H4 A1.5 1.5 0 0 1 2.5 12 V6 A1.5 1.5 0 0 1 4 4.5 Z M9 13.5 V17.5 M6 17.5 H12 M18.2 8 H20.3 A1.2 1.2 0 0 1 21.5 9.2 V18.3 A1.2 1.2 0 0 1 20.3 19.5 H18.2 A1.2 1.2 0 0 1 17 18.3 V9.2 A1.2 1.2 0 0 1 18.2 8 Z",
  add: "M12 5 V19 M5 12 H19",
  minus: "M5 12 H19",
  check: "M5 12.5 L10 17.5 L19 7",
  close: "M6 6 L18 18 M18 6 L6 18",
  warning: "M12 4 L21 19.5 H3 Z M12 10 V14 M12 16.9 V17",
  error: "M12 3.5 A8.5 8.5 0 1 0 12 20.5 A8.5 8.5 0 1 0 12 3.5 Z M12 8 V13 M12 16.4 V16.5",
  offline: "M12 3.5 A8.5 8.5 0 1 0 12 20.5 A8.5 8.5 0 1 0 12 3.5 Z M6 6 L18 18",
  sync: "M19.5 12 A7.5 7.5 0 0 0 6 7.5 M6 4 V7.5 H9.5 M4.5 12 A7.5 7.5 0 0 0 18 16.5 M18 20 V16.5 H14.5",
  refresh: "M19.5 12 A7.5 7.5 0 1 1 16.5 6 M16.5 2.5 V6 H13",
  lock: "M7 10.5 H17 A2 2 0 0 1 19 12.5 V18.5 A2 2 0 0 1 17 20.5 H7 A2 2 0 0 1 5 18.5 V12.5 A2 2 0 0 1 7 10.5 Z M8 10.5 V7.5 A4 4 0 0 1 16 7.5 V10.5",
  key: "M8 11.5 A3.5 3.5 0 1 0 8 18.5 A3.5 3.5 0 1 0 8 11.5 Z M10.5 12.5 L19 4 M15.5 7.5 L18 10",
  pause: "M9 6 V18 M15 6 V18",
  play: "M8 5.5 L18.5 12 L8 18.5 Z",
  open: "M13 5 H19 V11 M19 5 L11 13 M17 14 V18 A1.5 1.5 0 0 1 15.5 19.5 H6 A1.5 1.5 0 0 1 4.5 18 V8.5 A1.5 1.5 0 0 1 6 7 H10",
  copy: "M9.5 8 H18 A1.5 1.5 0 0 1 19.5 9.5 V18 A1.5 1.5 0 0 1 18 19.5 H9.5 A1.5 1.5 0 0 1 8 18 V9.5 A1.5 1.5 0 0 1 9.5 8 Z M16 8 V6 A1.5 1.5 0 0 0 14.5 4.5 H6 A1.5 1.5 0 0 0 4.5 6 V14.5 A1.5 1.5 0 0 0 6 16 H8",
  file: "M7 3.5 H14 L18.5 8 V19 A1.5 1.5 0 0 1 17 20.5 H7 A1.5 1.5 0 0 1 5.5 19 V5 A1.5 1.5 0 0 1 7 3.5 Z M14 3.5 V8 H18.5",
  print: "M7 9 V4.5 H17 V9 M7 17.5 H5 A1.5 1.5 0 0 1 3.5 16 V10.5 A1.5 1.5 0 0 1 5 9 H19 A1.5 1.5 0 0 1 20.5 10.5 V16 A1.5 1.5 0 0 1 19 17.5 H17 M7 14 H17 V20.5 H7 Z",
  qr: "M4.5 4.5 H10 V10 H4.5 Z M14 4.5 H19.5 V10 H14 Z M4.5 14 H10 V19.5 H4.5 Z M14 14 H16.5 V16.5 H14 Z M19.5 14 V14.1 M19.5 19.4 V19.5 M16.5 19.5 H14"
}

// The icon of each action Model.problemActions offers, by its id.
var ACTIONS = {
  confirm: "check",
  rescan: "refresh",
  rotate: "key",
  original: "file",
  conflict: "copy",
  both: "add",
  dismiss: "close",
  sheet: "print",
  giveUp: "offline"
}

// The icon and the tone of each state Model.barState gives.
var STATES = {
  ok: "check",
  syncing: "sync",
  problem: "warning",
  offline: "offline",
  silent: "offline"
}

if (typeof module !== "undefined") {
  module.exports = { PATHS: PATHS, ACTIONS: ACTIONS, STATES: STATES }
}
