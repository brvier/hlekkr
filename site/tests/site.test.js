// Tests of the website: its strings, and the pages build.js writes from
// them. Run by `make shell-test`.
const test = require("node:test")
const assert = require("node:assert")
const fs = require("node:fs")
const os = require("node:os")
const path = require("node:path")
const site = require("../build.js")

const SITE = path.join(__dirname, "..")
const TEMPLATES = ["index.html", "card.html", "404.html"]

const out = fs.mkdtempSync(path.join(os.tmpdir(), "site-"))
site.build(out)
test.after(() => fs.rmSync(out, { recursive: true, force: true }))

const catalogs = {}
for (const language of site.LANGUAGES) catalogs[language] = site.catalog(language)

function template(name) {
  return fs.readFileSync(path.join(SITE, "src", name), "utf8")
}

function built(language) {
  return fs.readFileSync(path.join(out, site.folder(language), "index.html"), "utf8")
}

function placeholders(text) {
  return Array.from(text.matchAll(/\{\{([\w.-]+)\}\}/g), (found) => found[1])
}

test("every language has the same strings, none empty", () => {
  const first = Object.keys(catalogs[site.LANGUAGES[0]]).sort()
  for (const language of site.LANGUAGES) {
    assert.deepStrictEqual(Object.keys(catalogs[language]).sort(), first, language)
    for (const [key, value] of Object.entries(catalogs[language])) {
      assert.ok(value.trim() !== "", `${language}: ${key} is empty`)
    }
  }
})

test("every string is shown somewhere", () => {
  // lang.name is the text of the link to a language, written by build.js.
  const used = new Set(["lang.name"])
  for (const name of TEMPLATES) for (const key of placeholders(template(name))) used.add(key)
  for (const language of site.LANGUAGES) {
    for (const value of Object.values(catalogs[language])) for (const key of placeholders(value)) used.add(key)
  }
  for (const key of Object.keys(catalogs[site.LANGUAGES[0]])) assert.ok(used.has(key), `${key} is not used`)
})

test("a string that goes into an attribute holds no markup", () => {
  const inAttribute = new Set()
  for (const name of TEMPLATES) {
    for (const found of template(name).matchAll(/="([^"]*)"/g)) {
      for (const key of placeholders(found[1])) inAttribute.add(key)
    }
  }
  assert.ok(inAttribute.has("meta.description"))
  for (const language of site.LANGUAGES) {
    for (const key of inAttribute) {
      const value = catalogs[language][key]
      if (value !== undefined) assert.doesNotMatch(value, /[<>"]/, `${language}: ${key}`)
    }
  }
})

test("French keeps its punctuation on the line of the word before it", () => {
  for (const [key, value] of Object.entries(catalogs.fr)) {
    assert.doesNotMatch(value, / [:;?!»]|« /, key)
  }
  assert.match(catalogs.fr["meta.title"], / :/)
})

test("each language has its page, which names the others", () => {
  for (const language of site.LANGUAGES) {
    const html = built(language)
    assert.match(html, new RegExp(`<html lang="${language}">`))
    assert.doesNotMatch(html, /\{\{|\}\}/, "a placeholder is left")
    for (const other of site.LANGUAGES) {
      assert.match(html, new RegExp(`<link rel="alternate" hreflang="${other}" href="https://[^"]+/${site.folder(other)}">`))
      if (other !== language) assert.match(html, new RegExp(`<a class="lang" href="[^"]+" hreflang="${other}"`))
    }
  }
})

test("the page of a missing address works from any address", () => {
  const html = fs.readFileSync(path.join(out, "404.html"), "utf8")
  assert.doesNotMatch(html, /\{\{|\}\}|<script/)
  for (const found of html.matchAll(/(?:src|href)="([^"]+)"/g)) assert.match(found[1], /^\//, found[0])
  for (const language of site.LANGUAGES) assert.ok(html.includes(`href="/${site.folder(language)}" hreflang="${language}"`))
})

test("a page runs no script and loads nothing from another site", () => {
  for (const language of site.LANGUAGES) {
    const html = built(language)
    assert.doesNotMatch(html, /<script|<iframe|<object|<embed|\son\w+=/i)
    for (const found of html.matchAll(/<(?:img|link rel="(?:stylesheet|icon)")[^>]*?(?:src|href)="([^"]+)"/g)) {
      assert.doesNotMatch(found[1], /^(?:[a-z]+:)?\/\//i, found[0])
    }
  }
  const css = fs.readFileSync(path.join(out, "style.css"), "utf8")
  assert.doesNotMatch(css, /@import|@font-face|url\(/i)
})

test("every link inside the site leads somewhere", () => {
  const pages = site.LANGUAGES.map((language) => site.folder(language) + "index.html").concat("404.html")
  for (const name of pages) {
    const html = fs.readFileSync(path.join(out, name), "utf8")
    const here = path.join(out, path.dirname(name))
    let seen = 0
    for (const found of html.matchAll(/(?:src|href)="([^"]+)"/g)) {
      const target = found[1]
      if (/^[a-z]+:/i.test(target)) continue
      seen++
      if (target.startsWith("#")) {
        assert.ok(html.includes(`id="${target.slice(1)}"`), `${name}: no ${target}`)
        continue
      }
      // A link that starts at the root of the site, or from the page.
      let file = path.join(target.startsWith("/") ? out : here, target.replace(/[?#].*$/, ""))
      if (fs.statSync(file, { throwIfNoEntry: false })?.isDirectory()) file = path.join(file, "index.html")
      assert.ok(fs.existsSync(file), `${name}: ${target} is missing`)
    }
    assert.ok(seen > 4, name)
  }
  for (const name of ["robots.txt", "sitemap.xml", "card.png", "favicon.svg"]) {
    assert.ok(fs.existsSync(path.join(out, name)), name)
  }
})

test("the pages give the changelog's version and its files", () => {
  const { version } = site.release()
  assert.match(fs.readFileSync(path.join(SITE, "../CHANGELOG.md"), "utf8"), new RegExp(`^## \\[${version.replaceAll(".", "\\.")}\\]`, "m"))
  for (const language of site.LANGUAGES) {
    const html = built(language)
    const files = Array.from(html.matchAll(/href="[^"]+\/releases\/download\/v([^/"]+)\/([^"]+)"/g))
    assert.strictEqual(files.length, 5)
    for (const found of files) {
      assert.strictEqual(found[1], version)
      if (found[2] !== "SHA256SUMS") assert.ok(found[2].includes(version), found[2])
    }
  }
})

test("the project's name is written in core/brand only", () => {
  const { name } = site.brand()
  const sources = ["build.js", "card.js", "tests/site.test.js"]
    .concat(fs.readdirSync(path.join(SITE, "src")).filter((file) => !file.endsWith(".png")).map((file) => "src/" + file))
    .concat(fs.readdirSync(path.join(SITE, "i18n")).map((file) => "i18n/" + file))
  for (const file of sources) {
    const text = fs.readFileSync(path.join(SITE, file), "utf8")
    assert.ok(!text.toLowerCase().includes(name.toLowerCase()), `${file} names the project`)
  }
  assert.ok(built(site.LANGUAGES[0]).includes(site.brand().display))
})
