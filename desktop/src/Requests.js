// Requests to the daemon's local API (docs/API.md), each as
// { method, path, body }. Pure functions, so that node can test them
// (tests/requests.test.js); the window hands them to daemon.run.

function segment(text) {
  return encodeURIComponent(String(text))
}

function folder(id, rest) {
  return "/folders/" + segment(id) + (rest ? "/" + rest : "")
}

function request(method, path, body) {
  return { method: method, path: path, body: body === undefined ? null : body }
}

// forProblem: the request behind one of the actions Model.problemActions
// lists for a problem, by the action's id; null for one that takes more than
// a request (a question, a view).
function forProblem(p, actionId) {
  switch (actionId) {
  case "rescan":
    return request("POST", folder(p.folder, "rescan"))
  case "rotate":
    return request("POST", folder(p.folder, "rotate-key"))
  case "original":
  case "conflict":
  case "both":
    return request("POST", "/conflicts/resolve", { folder: p.folder, name: p.name, keep: actionId })
  case "dismiss":
    var body = { kind: p.kind }
    if (p.folder) body.folder = p.folder
    if (p.device) body.device = p.device
    if (p.source) body.source = p.source
    return request("POST", "/problems/dismiss", body)
  }
  return null
}

// giveUp: waiting no more for the node of a restoration that a problem names.
function giveUp(p) {
  return request("POST", "/problems/dismiss", { kind: p.kind, device: p.device })
}

function setPaused(folderId, paused) {
  return request("POST", folder(folderId, paused ? "pause" : "resume"))
}

// confirmDeletions applies the deletions that wait in a folder, no more than
// the count the person was shown.
function confirmDeletions(folderId, count) {
  return request("POST", folder(folderId, "confirm-deletions"), { count: count })
}

function share(folderId, deviceId) {
  return request("POST", folder(folderId, "devices"), { device: deviceId })
}

function unshare(folderId, deviceId) {
  return request("DELETE", folder(folderId, "devices/" + segment(deviceId)))
}

function removeFolder(folderId) {
  return request("DELETE", folder(folderId))
}

function revoke(deviceId) {
  return request("DELETE", "/devices/" + segment(deviceId))
}

// accept: an offered folder kept at path; its name and its devices come from
// the offer.
function accept(folderId, path) {
  return request("POST", "/folders", { id: folderId, path: String(path).trim() })
}

function ignore(folderId) {
  return request("POST", "/offered/" + segment(folderId) + "/ignore")
}

// createFolder: a new folder under an id the caller made (Model.newFolderId).
function createFolder(id, path, label, type, deviceIds) {
  var body = { id: id, path: String(path).trim(), label: label }
  if (type && type !== "sendreceive") body.type = type
  if (deviceIds && deviceIds.length > 0) body.devices = deviceIds
  return request("POST", "/folders", body)
}

function recoverySheet() {
  return request("POST", "/recovery-sheet")
}

// grant: the trust and the folders a pairing code or an adoption gives.
function grant(body, untrusted, folderIds) {
  if (untrusted) body.trust = "untrusted"
  if (folderIds && folderIds.length > 0) body.folders = folderIds
  return body
}

function pairing(untrusted, folderIds) {
  return request("POST", "/pairing", grant({}, untrusted, folderIds))
}

function adopt(payload, untrusted, folderIds) {
  return request("POST", "/pairing/adopt", grant({ payload: String(payload).trim() }, untrusted, folderIds))
}

// use: joining the group of the device that shows a pairing code.
function use(payload) {
  return request("POST", "/pairing/use", { payload: String(payload).trim() })
}

// isPairString: whether a text is the string of a pairing code. Only such a
// string is sent to be used: anything else would be another request.
function isPairString(text) {
  return /^[a-z][a-z0-9+.-]*:\/\/pair\?\S+$/i.test(String(text || "").trim())
}

// isJoinString: the same for the string a device without a screen shows.
function isJoinString(text) {
  return /^[a-z][a-z0-9+.-]*:\/\/join\?\S+$/i.test(String(text || "").trim())
}

if (typeof module !== "undefined") {
  module.exports = {
    forProblem: forProblem,
    giveUp: giveUp,
    setPaused: setPaused,
    confirmDeletions: confirmDeletions,
    share: share,
    unshare: unshare,
    removeFolder: removeFolder,
    revoke: revoke,
    accept: accept,
    ignore: ignore,
    createFolder: createFolder,
    recoverySheet: recoverySheet,
    pairing: pairing,
    adopt: adopt,
    use: use,
    isPairString: isPairString,
    isJoinString: isJoinString
  }
}
