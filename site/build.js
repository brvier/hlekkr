#!/usr/bin/env node
// Builds the website (docs/DECISIONS.md D56): one page per language, from
// src/index.html and i18n/<language>.json, into site/dist or the directory
// given as argument. No dependency, no script in the pages it writes.
//
// What the pages say about the project is read where it is written: its name
// in core/brand, its version in CHANGELOG.md, its stone and its runes in the
// files docs/img/icon.py draws, its pictures in docs/img.
"use strict"

const crypto = require("node:crypto")
const fs = require("node:fs")
const path = require("node:path")

const SITE = __dirname
const ROOT = path.join(SITE, "..")

// The first language is served at the root, the others under /<language>/.
const LANGUAGES = ["en", "fr"]

function read(...parts) {
  return fs.readFileSync(path.join(...parts), "utf8")
}

// brand: the project's name, lowercase and as shown.
function brand() {
  const source = read(ROOT, "core/brand/brand.go")
  const name = /^const Name = "([^"]+)"$/m.exec(source)
  const display = /^const DisplayName = "([^"]+)"$/m.exec(source)
  if (!name || !display) throw new Error("core/brand/brand.go: Name or DisplayName not found")
  return { name: name[1], display: display[1] }
}

// release: the latest version of the changelog and its day.
function release() {
  const found = /^## \[(\d+\.\d+\.\d+)\] - (\d{4}-\d{2}-\d{2})$/m.exec(read(ROOT, "CHANGELOG.md"))
  if (!found) throw new Error("CHANGELOG.md: no version found")
  return { version: found[1], day: found[2] }
}

// typography: French puts a space before a colon, a semicolon, a question
// or exclamation mark and inside its quotation marks, and a line must not
// break there. The catalogs are written with plain spaces.
function typography(language, text) {
  if (language !== "fr") return text
  return text.replace(/ ([:;?!»])/g, "\u00a0$1").replace(/« /g, "«\u00a0")
}

function catalog(language) {
  const strings = JSON.parse(read(SITE, "i18n", language + ".json"))
  for (const key of Object.keys(strings)) strings[key] = typography(language, strings[key])
  return strings
}

// folder: where a language's page is, from the root of the site.
function folder(language) {
  return language === LANGUAGES[0] ? "" : language + "/"
}

// expand: replaces every {{key}} by what lookup gives for it, again in what
// it gives. An unknown key stops the build instead of leaving a hole.
function expand(text, lookup, depth) {
  if ((depth || 0) > 5) throw new Error("placeholders nested too deep")
  let again = false
  const out = text.replace(/\{\{([\w.-]+)\}\}/g, function (_, key) {
    const value = lookup(key)
    if (value === undefined) throw new Error("unknown placeholder {{" + key + "}}")
    if (value.includes("{{")) again = true
    return value
  })
  return again ? expand(out, lookup, (depth || 0) + 1) : out
}

// inline: a drawing of docs/img without its comment, with attributes added
// to its root, to be put in the page itself.
function inline(file, attributes) {
  return read(ROOT, "docs/img", file)
    .replace(/<!--[\s\S]*?-->\s*/g, "")
    .replace(/^<svg /, "<svg " + attributes + " ")
    .trim()
}

// rune: the rune of the name's nth letter, as the icon draws it; a section
// past the end of the name starts over.
function rune(name, n) {
  const letter = name[n % name.length]
  return '<svg class="rune" aria-hidden="true"><use href="#rune-' + letter + '"/></svg>'
}

// values: what a page of this language can name besides its catalog.
function values(language, catalogs, css) {
  const b = brand()
  const r = release()
  const url = "https://" + b.name + ".rvier.fr"
  const repo = "https://github.com/brvier/" + b.name
  const base = folder(language) ? "../" : ""
  const day = new Intl.DateTimeFormat(language, { dateStyle: "long", timeZone: "UTC" })
    .format(new Date(r.day + "T00:00:00Z"))
  const alternates = LANGUAGES.map(function (l) {
    return '<link rel="alternate" hreflang="' + l + '" href="' + url + "/" + folder(l) + '">'
  }).concat('<link rel="alternate" hreflang="x-default" href="' + url + '/">').join("\n  ")
  const languages = LANGUAGES.filter(function (l) { return l !== language }).map(function (l) {
    const href = base + folder(l) || "./"
    return '<li><a class="lang" href="' + href + '" hreflang="' + l + '" lang="' + l + '">' +
      catalogs[l]["lang.name"] + "</a></li>"
  }).join("")
  const homes = LANGUAGES.map(function (l, i) {
    return '<a class="btn' + (i === 0 ? " main" : "") + '" href="/' + folder(l) + '" hreflang="' + l + '" lang="' + l + '">' +
      catalogs[l]["lang.name"] + "</a>"
  }).join("\n        ")
  return {
    name: b.name,
    Name: b.display,
    version: r.version,
    day: day,
    url: url,
    host: url.replace(/^https:\/\//, ""),
    repo: repo,
    blob: repo + "/blob/main",
    files: repo + "/releases/download/v" + r.version,
    lang: language,
    base: base,
    canonical: url + "/" + folder(language),
    alternates: alternates,
    languages: languages,
    homes: homes,
    css: css,
    sprite: inline("runes.svg", 'class="sprite" aria-hidden="true"'),
    stone: inline("pierre.svg", 'aria-hidden="true"'),
  }
}

// page: a template of src/ in one language.
function page(template, language, catalogs, css) {
  const vars = values(language, catalogs, css)
  const strings = catalogs[language]
  return expand(read(SITE, "src", template), function (key) {
    const n = /^rune\.(\d+)$/.exec(key)
    if (n) return rune(vars.name, Number(n[1]))
    if (Object.hasOwn(vars, key)) return vars[key]
    if (Object.hasOwn(strings, key)) return strings[key]
    return undefined
  })
}

function write(file, content) {
  fs.mkdirSync(path.dirname(file), { recursive: true })
  fs.writeFileSync(file, content)
}

// build: the whole site into out. Files already there are replaced, nothing
// is removed.
function build(out) {
  const catalogs = {}
  for (const language of LANGUAGES) catalogs[language] = catalog(language)
  const style = fs.readFileSync(path.join(SITE, "src/style.css"))
  const css = crypto.createHash("sha256").update(style).digest("hex").slice(0, 8)

  const pictures = new Set()
  for (const language of LANGUAGES) {
    const html = page("index.html", language, catalogs, css)
    for (const found of html.matchAll(/="(?:\.\.\/)?img\/([\w.-]+)"/g)) pictures.add(found[1])
    write(path.join(out, folder(language), "index.html"), html)
  }
  write(path.join(out, "404.html"), page("404.html", LANGUAGES[0], catalogs, css))
  write(path.join(out, "style.css"), style)
  write(path.join(out, "favicon.svg"), fs.readFileSync(path.join(ROOT, "docs/img/icone.svg")))
  write(path.join(out, "logo.svg"), fs.readFileSync(path.join(ROOT, "docs/img/logo.svg")))
  write(path.join(out, "card.png"), fs.readFileSync(path.join(SITE, "src/card.png")))
  for (const picture of pictures) {
    write(path.join(out, "img", picture), fs.readFileSync(path.join(ROOT, "docs/img", picture)))
  }

  const url = values(LANGUAGES[0], catalogs, css).url
  write(path.join(out, "robots.txt"), "User-agent: *\nAllow: /\nSitemap: " + url + "/sitemap.xml\n")
  write(path.join(out, "sitemap.xml"),
    '<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">\n' +
    LANGUAGES.map(function (l) { return "  <url><loc>" + url + "/" + folder(l) + "</loc></url>\n" }).join("") +
    "</urlset>\n")
}

module.exports = { LANGUAGES: LANGUAGES, brand: brand, release: release, catalog: catalog, folder: folder, page: page, build: build }

if (require.main === module) {
  const out = process.argv[2] || path.join(SITE, "dist")
  build(out)
  console.log(path.relative(process.cwd(), out) || ".")
}
