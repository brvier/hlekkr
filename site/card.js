#!/usr/bin/env node
// Draws src/card.png, the picture a link to the site shows when it is shared
// (1200 by 630), from src/card.html in the first language. Needs Chromium
// (CHROMIUM names another binary); run by `make site-card` when the title,
// the name or the stone changes. The picture is committed: building the site
// needs no browser.
"use strict"

const childProcess = require("node:child_process")
const fs = require("node:fs")
const os = require("node:os")
const path = require("node:path")
const site = require("./build.js")

const language = site.LANGUAGES[0]
const catalogs = {}
for (const l of site.LANGUAGES) catalogs[l] = site.catalog(l)

const work = fs.mkdtempSync(path.join(os.tmpdir(), "card-"))
try {
  const html = path.join(work, "card.html")
  const png = path.join(work, "card.png")
  fs.writeFileSync(html, site.page("card.html", language, catalogs, ""))
  childProcess.execFileSync(process.env.CHROMIUM || "chromium", [
    "--headless=new", "--disable-gpu", "--hide-scrollbars",
    "--user-data-dir=" + path.join(work, "profile"),
    "--window-size=1200,630", "--screenshot=" + png, "file://" + html,
  ], { stdio: ["ignore", "ignore", "inherit"] })
  fs.copyFileSync(png, path.join(__dirname, "src/card.png"))
} finally {
  fs.rmSync(work, { recursive: true, force: true })
}
console.log("site/src/card.png")
