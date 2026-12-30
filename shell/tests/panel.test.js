// Runs the tests of the panel and of its window (qml/), without a display and
// with stand-ins for the modules of Quickshell and of Omarchy. They need Qt's
// QML test runner: where it is not installed, they are skipped.
"use strict"

const test = require("node:test")
const assert = require("node:assert/strict")
const fs = require("node:fs")
const path = require("node:path")
const { spawnSync } = require("node:child_process")

const RUNNER = "/usr/lib/qt6/bin/qmltestrunner"

test("the panel and its window", { skip: !fs.existsSync(RUNNER) && RUNNER + " is not installed" }, () => {
  const dir = path.join(__dirname, "qml")
  const run = spawnSync(RUNNER, ["-import", path.join(dir, "modules"), "-input", dir], {
    encoding: "utf8",
    env: {
      ...process.env,
      QT_QPA_PLATFORM: "offscreen",
      QT_QUICK_CONTROLS_STYLE: "Basic",
      QT_FORCE_STDERR_LOGGING: "1",
      QML_XHR_ALLOW_FILE_READ: "1",
      QML_DISABLE_DISK_CACHE: "1"
    }
  })
  assert.equal(run.status, 0, run.stdout + run.stderr)
})
