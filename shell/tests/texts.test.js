// What the interface shows comes from other devices too: the name of one, the
// label of a folder, a file. Qt guesses the format of a text unless it is told,
// and "<img src=...>" in a name would then be fetched. These tests read the QML
// of the panel and of the desktop application, where one text without a format
// is easily added.
"use strict"

const test = require("node:test")
const assert = require("node:assert/strict")
const fs = require("node:fs")
const path = require("node:path")

const ROOT = path.join(__dirname, "..", "..")
const FILES = ["shell", "desktop/src"].flatMap(dir =>
  fs.readdirSync(path.join(ROOT, dir)).filter(name => name.endsWith(".qml")).map(name => dir + "/" + name))

// What guesses the format of its text unless it is told, what cannot be told
// (Qt's own controls, in the desktop application), and what a person types in.
const TOLD = ["Text", "Label"]
const GUESSED = ["Button", "RadioButton", "Dialog"]
const TYPED = ["TextField", "TextInput", "TextArea", "TextEdit"]

// blocks lists the objects of a QML file: the type of each, where it starts,
// and what is written directly in it, without its own objects.
function blocks(source) {
  const all = []
  const open = []
  const text = source.replace(/\/\*[^]*?\*\/|\/\/.*|"(?:\\.|[^"\\\n])*"/g, found =>
    found.startsWith("\"") ? found.replace(/[{}]/g, " ") : found.replace(/[^\n]/g, " "))
  for (let i = 0; i < text.length; i++) {
    if (text[i] === "{") {
      const type = /(?:^|[\s:])([A-Z]\w*)\s*$/.exec(text.slice(0, i))
      open.push({ type: type ? type[1] : "", line: text.slice(0, i).split("\n").length, own: "" })
    } else if (text[i] === "}") {
      all.push(open.pop())
    } else if (open.length) {
      open[open.length - 1].own += text[i]
    }
  }
  assert.equal(open.length, 0)
  return all
}

const OBJECTS = FILES.flatMap(file =>
  blocks(fs.readFileSync(path.join(ROOT, file), "utf8")).map(object => ({ file, ...object })))
const where = object => object.file + ":" + object.line

test("every text is shown as it is", () => {
  const told = OBJECTS.filter(object => TOLD.includes(object.type))
  assert.ok(told.length > 5)
  assert.deepEqual(told.filter(object => !/\btextFormat:\s*\w+\.PlainText\b/.test(object.own)).map(where), [])
  assert.deepEqual(OBJECTS.filter(object => /\btextFormat:(?!\s*\w+\.PlainText\b)/.test(object.own)).map(where), [])
})

test("the controls that guess a format only show our own words", () => {
  const guessed = OBJECTS.filter(object => object.file.startsWith("desktop/") && GUESSED.includes(object.type))
  assert.ok(guessed.length > 5)
  assert.deepEqual(guessed.filter(object => /(^|[\n;])\s*(text|title):(?!\s*win\.tr\()/.test(object.own)).map(where), [])
  const hinted = OBJECTS.filter(object => /\bplaceholderText:/.test(object.own))
  assert.ok(hinted.length > 5)
  assert.deepEqual(hinted.filter(object => /\bplaceholderText:.*(\n\s*[?:].*)*\.arg\((?!Model\.unmarked\()/.test(object.own)).map(where), [])
})

// A binding gives its value again when what it reads changes, over what was
// typed: a field gets its first value once, by an assignment.
test("nothing is written over what is typed", () => {
  const typed = OBJECTS.filter(object => TYPED.includes(object.type) && !/\breadOnly:\s*true\b/.test(object.own))
  assert.ok(typed.length > 5)
  assert.deepEqual(typed.filter(object => /(^|[\n;])\s*text:/.test(object.own)).map(where), [])
})
