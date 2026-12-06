import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import Quickshell
import qs.Commons
import qs.Commons as Commons
import qs.Ui
import "Model.js" as Model

// Management window: every folder and device, with what the bar's panel
// leaves to the command line. Share a folder with a device or take it back,
// create a folder for chosen devices, stop a folder, remove a device from the
// group, pair with granted folders, adopt a device without a screen.
// Opened from the panel, or with
//   omarchy-shell shell summon fr.rvier.hlekkr '{"folder": "ID"}'
// ("device" instead of "folder" opens a device; "socket" picks the API).
// Like the panel, it only runs the command-line client (Service.qml).
Item {
  id: root

  property var shell: null
  property var manifest: null
  property bool opened: false
  property bool closingFromHost: false
  property string socket: ""

  // What the right side shows: "folder", "device" or "offered" with viewId,
  // "new-folder" or "pair"; empty when nothing is chosen.
  property string view: ""
  property string viewId: ""

  // A destructive action waiting for confirmation: { message, confirmText, action }.
  property var pending: null
  property double now: Date.now()

  readonly property color foreground: Commons.Color.foreground
  readonly property color background: Commons.Color.background
  readonly property color urgent: Commons.Color.urgent
  readonly property color dim: Util.alpha(foreground, 0.62)
  readonly property color rule: Util.alpha(foreground, 0.12)
  readonly property string fontFamily: Style.font.family
  readonly property var ov: sync.overview
  readonly property string pluginId: (manifest && manifest.id) || "fr.rvier.hlekkr"

  readonly property var folder: view === "folder" ? find(ov.folders, viewId) : null
  readonly property var device: view === "device" ? find(ov.devices, viewId) : null
  readonly property var offered: view === "offered" ? find(ov.status.offered, viewId) : null

  readonly property string stateText: {
    switch (sync.syncState) {
    case "offline": return tr("state.offline")
    case "problem": return catalog.tn("state.problem", sync.problemCount).arg(fmt(sync.problemCount))
    case "syncing": return tr("state.syncing")
    }
    return tr("state.ok")
  }

  function tr(key, fallback) { return catalog.t(key) || fallback || key }
  function fmt(v, d) { return Commons.I18n.formatNumber(v, d) }

  function find(list, id) {
    for (var i = 0; i < (list || []).length; i++)
      if (list[i].id === id) return list[i]
    return null
  }

  function show(kind, id) {
    view = kind
    viewId = id || ""
    detailFlick.contentY = 0
  }

  function deviceTitle(d, id) {
    return d ? (d.name || Model.shortId(d.id)) : Model.shortId(id)
  }

  function typeLabel(type) {
    return tr("type." + type, type)
  }

  // ask shows the confirmation dialog, cancel selected, for an action that
  // is hard to undo.
  function ask(message, confirmText, action) {
    confirm.selectedIndex = 0
    pending = { message: message, confirmText: confirmText, action: action }
  }

  function open(payloadJson) {
    var p = {}
    try { p = JSON.parse(payloadJson || "{}") || {} } catch (e) {}
    if (typeof p.socket === "string") root.socket = p.socket
    if (typeof p.folder === "string") show("folder", p.folder)
    else if (typeof p.device === "string") show("device", p.device)
    closingFromHost = false
    opened = true
    window.visible = true
    // The window is mapped after this call: take the keyboard then.
    Qt.callLater(function() { if (root.opened) keys.forceActiveFocus() })
  }

  // Host-initiated close (shell hide): it already knows.
  function close() {
    closingFromHost = true
    window.visible = false
    closingFromHost = false
    opened = false
    pending = null
  }

  // User-initiated close (Escape, the window's close button): tell the
  // shell, so that the next summon opens it again.
  function requestClose() {
    if (shell && typeof shell.hide === "function") shell.hide(pluginId)
    else close()
  }

  Commons.Translations {
    id: catalog
    directory: Qt.resolvedUrl("i18n")
  }

  Service {
    id: sync
    settings: ({ socket: root.socket })
    strings: catalog
    panelOpen: root.opened
  }

  Timer {
    interval: 1000
    repeat: true
    running: root.opened
    onTriggered: root.now = Date.now()
  }

  FloatingWindow {
    id: window
    visible: false
    title: root.tr("manager.title")
    color: root.background
    implicitWidth: 980
    implicitHeight: 700
    minimumSize: Qt.size(720, 480)

    onVisibleChanged: if (!visible && !root.closingFromHost) root.requestClose()

    FocusScope {
      id: keys
      anchors.fill: parent
      focus: true

      Keys.onPressed: function(event) {
        if (confirm.opened) {
          event.accepted = confirm.handleKey(event)
          return
        }
        if (event.key === Qt.Key_Escape) {
          root.requestClose()
          event.accepted = true
        } else if (event.key === Qt.Key_F5) {
          sync.refresh()
          event.accepted = true
        }
      }

      RowLayout {
        anchors.fill: parent
        anchors.margins: Style.space(16)
        spacing: Style.space(16)

        // ------------------------------------------------------ the list
        Flickable {
          id: listFlick
          Layout.preferredWidth: Style.space(300)
          Layout.fillHeight: true
          contentWidth: width
          contentHeight: list.implicitHeight
          clip: true
          boundsBehavior: Flickable.StopAtBounds
          ScrollBar.vertical: ScrollBar { policy: ScrollBar.AsNeeded }

          Column {
            id: list
            width: listFlick.width
            spacing: Style.space(4)

            PanelHero {
              width: parent.width
              title: sync.online && root.ov.status.name ? root.ov.status.name : root.tr("title")
              meta: root.stateText
              foreground: root.foreground
              fontFamily: root.fontFamily
              iconOpacity: sync.online ? 1.0 : 0.5
              iconComponent: Component {
                Text {
                  text: Model.barGlyph(sync.syncState)
                  color: sync.hasErrors ? root.urgent : root.foreground
                  font.family: root.fontFamily
                  font.pixelSize: Style.font.display
                }
              }
            }

            Message {
              visible: sync.loaded && !sync.online
              text: root.tr("state.offlineHelp").arg(Model.CLI.replace("ctl", "d"))
            }

            Header { visible: sync.online; text: root.tr("section.folders") }
            Repeater {
              model: sync.online ? root.ov.folders : []
              Entry {
                required property var modelData
                glyph: Model.folderGlyph(modelData)
                glyphColor: modelData.state === "error" ? root.urgent : root.foreground
                title: Model.folderTitle(modelData)
                meta: Model.folderMeta(modelData, root.tr, root.fmt)
                selected: root.view === "folder" && root.viewId === modelData.id
                onClicked: root.show("folder", modelData.id)
              }
            }
            Entry {
              visible: sync.online
              glyph: Model.GLYPHS.add
              title: root.tr("manager.newFolder")
              selected: root.view === "new-folder"
              onClicked: root.show("new-folder")
            }

            Header {
              visible: sync.online && root.ov.status.offered.length > 0
              text: root.tr("section.offered")
            }
            Repeater {
              model: sync.online ? root.ov.status.offered : []
              Entry {
                required property var modelData
                glyph: Model.GLYPHS.offered
                title: modelData.label || modelData.id
                meta: root.tr("manager.offeredBy").arg(Model.deviceName(modelData.device, root.ov.devices))
                selected: root.view === "offered" && root.viewId === modelData.id
                onClicked: root.show("offered", modelData.id)
              }
            }

            Header { visible: sync.online; text: root.tr("section.devices") }
            Repeater {
              model: sync.online ? root.ov.devices : []
              Entry {
                required property var modelData
                glyph: modelData.connected ? Model.GLYPHS.device : Model.GLYPHS.deviceOff
                glyphColor: modelData.problem ? root.urgent : (modelData.connected ? root.foreground : root.dim)
                title: root.deviceTitle(modelData, modelData.id)
                meta: Model.deviceMeta(modelData, root.now, root.tr, root.fmt)
                selected: root.view === "device" && root.viewId === modelData.id
                onClicked: root.show("device", modelData.id)
              }
            }
            Entry {
              visible: sync.online
              glyph: Model.GLYPHS.pair
              title: root.tr("manager.addDevice")
              selected: root.view === "pair"
              onClicked: root.show("pair")
            }
          }
        }

        Rectangle {
          Layout.fillHeight: true
          Layout.preferredWidth: 1
          color: root.rule
        }

        // ---------------------------------------------------- the detail
        Flickable {
          id: detailFlick
          Layout.fillWidth: true
          Layout.fillHeight: true
          contentWidth: width
          contentHeight: detail.implicitHeight
          clip: true
          boundsBehavior: Flickable.StopAtBounds
          ScrollBar.vertical: ScrollBar { policy: ScrollBar.AsNeeded }

          Column {
            id: detail
            width: detailFlick.width - Style.space(12)
            spacing: Style.space(12)

            Message {
              visible: text !== ""
              text: sync.lastError !== "" ? sync.lastError : sync.actionStatus
              color: sync.lastError !== "" ? root.urgent : root.dim
            }

            Loader {
              width: parent.width
              active: sync.online
              sourceComponent: {
                switch (root.view) {
                case "folder": return root.folder ? folderView : goneView
                case "device": return root.device ? deviceView : goneView
                case "offered": return root.offered ? offeredView : goneView
                case "new-folder": return newFolderView
                case "pair": return pairView
                }
                return emptyView
              }
            }
          }
        }
      }

      ConfirmDialog {
        id: confirm
        anchors.fill: parent
        z: 10
        opened: root.pending !== null
        message: root.pending ? root.pending.message : ""
        confirmText: root.pending ? root.pending.confirmText : ""
        cancelText: root.tr("pair.cancel")
        background: root.background
        foreground: root.foreground
        fontFamily: root.fontFamily
        onCanceled: root.pending = null
        onConfirmed: {
          var action = root.pending ? root.pending.action : null
          root.pending = null
          if (action) action()
        }
      }
    }
  }

  // ============================================================== views

  Component {
    id: emptyView
    Message { text: root.tr("manager.empty") }
  }

  Component {
    id: goneView
    Message { text: root.tr("manager.gone") }
  }

  // ------------------------------------------------------------ a folder
  Component {
    id: folderView
    Column {
      readonly property var f: root.folder || ({})
      readonly property var shared: Model.folderDevices(f, root.ov.devices)
      readonly property var candidates: Model.shareCandidates(f, root.ov.devices)
      readonly property var conflicts: Array.isArray(f.conflicts) ? f.conflicts : []
      readonly property var errors: Array.isArray(f.errors) ? f.errors : []
      spacing: Style.space(10)

      PanelHero {
        width: parent.width
        title: Model.folderTitle(f)
        meta: Model.folderMeta(f, root.tr, root.fmt)
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component {
          Text {
            text: Model.folderGlyph(root.folder)
            color: root.folder && root.folder.state === "error" ? root.urgent : root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.display
          }
        }
      }

      Message { text: f.path; color: root.foreground }
      Message { text: root.tr("manager.folderInfo").arg(f.id).arg(root.typeLabel(f.type)) }

      Flow {
        width: parent.width
        spacing: Style.space(8)
        Act {
          text: root.tr("action.open")
          onClicked: sync.openFolder(root.folder)
        }
        Act {
          text: root.tr("action.rescan")
          onClicked: sync.run(["rescan", root.folder.id])
        }
        Act {
          text: root.folder.paused ? root.tr("action.resume") : root.tr("action.pause")
          onClicked: sync.setPaused(root.folder, !root.folder.paused)
        }
        Act {
          text: root.tr("manager.stop")
          onClicked: {
            var id = root.folder.id
            root.ask(root.tr("manager.stopConfirm").arg(Model.folderTitle(root.folder)), root.tr("manager.stopButton"),
              function() { sync.removeFolder(id); root.show("", "") })
          }
        }
      }

      Column {
        visible: (f.pendingDeletions || 0) > 0
        width: parent.width
        spacing: Style.space(6)
        Message {
          text: catalog.tn("manager.deletions", f.pendingDeletions || 0).arg(root.fmt(f.pendingDeletions || 0))
          color: root.urgent
        }
        Act {
          text: root.tr("action.confirmDeletions")
          onClicked: sync.run(["confirm-deletions", root.folder.id])
        }
      }

      Header { text: root.tr("manager.sharedWith") }
      Message { visible: shared.length === 0; text: root.tr("manager.sharedNone") }
      Repeater {
        model: shared
        Line {
          required property var modelData
          glyph: modelData.device && modelData.device.connected ? Model.GLYPHS.device : Model.GLYPHS.deviceOff
          glyphColor: modelData.device && modelData.device.connected ? root.foreground : root.dim
          title: root.deviceTitle(modelData.device, modelData.id)
          meta: modelData.device ? Model.deviceMeta(modelData.device, root.now, root.tr, root.fmt) : root.tr("manager.unknownDevice")
          Small {
            iconText: Model.GLYPHS.unshare
            tooltipText: root.tr("manager.unshare")
            onClicked: sync.unshare(root.folder.id, modelData.id)
          }
        }
      }

      Header { visible: candidates.length > 0; text: root.tr("manager.shareWith") }
      Repeater {
        model: candidates
        Line {
          required property var modelData
          glyph: Model.GLYPHS.deviceOff
          glyphColor: root.dim
          title: root.deviceTitle(modelData, modelData.id)
          meta: Model.deviceMeta(modelData, root.now, root.tr, root.fmt)
          Small {
            iconText: Model.GLYPHS.add
            tooltipText: root.tr("manager.share")
            onClicked: sync.share(root.folder.id, modelData.id)
          }
        }
      }

      Header { visible: conflicts.length > 0; text: root.tr("manager.conflicts") }
      Repeater {
        model: conflicts
        Line {
          required property var modelData
          glyph: Model.GLYPHS.warning
          title: String(modelData)
          Small {
            iconText: Model.GLYPHS.keepOriginal
            tooltipText: root.tr("action.keepOriginal")
            onClicked: sync.run(["resolve", root.folder.id, String(modelData), "--keep", "original"])
          }
          Small {
            iconText: Model.GLYPHS.keepConflict
            tooltipText: root.tr("action.keepConflict")
            onClicked: sync.run(["resolve", root.folder.id, String(modelData), "--keep", "conflict"])
          }
          Small {
            iconText: Model.GLYPHS.keepBoth
            tooltipText: root.tr("action.keepBoth")
            onClicked: sync.run(["resolve", root.folder.id, String(modelData), "--keep", "both"])
          }
        }
      }

      Header { visible: errors.length > 0; text: root.tr("manager.errors") }
      Repeater {
        model: errors
        Line {
          required property var modelData
          glyph: Model.GLYPHS.error
          glyphColor: root.urgent
          title: String(modelData.name || "")
          meta: String(modelData.message || "")
        }
      }
    }
  }

  // ------------------------------------------------------------ a device
  Component {
    id: deviceView
    Column {
      readonly property var d: root.device || ({})
      readonly property var folders: Model.deviceFolders(d.id, root.ov.folders)
      readonly property var others: Model.deviceFolders(d.id, root.ov.folders, false)
      spacing: Style.space(10)

      PanelHero {
        width: parent.width
        title: root.deviceTitle(d, d.id)
        meta: Model.deviceMeta(d, root.now, root.tr, root.fmt)
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component {
          Text {
            text: root.device && root.device.connected ? Model.GLYPHS.device : Model.GLYPHS.deviceOff
            color: root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.display
          }
        }
      }

      Message {
        visible: !!d.problem
        text: String(d.problem || "")
        color: root.urgent
      }
      Message {
        visible: !!d.connected && !!d.address
        text: root.tr("manager.connectedBy").arg(String(d.address || ""))
      }
      Message {
        visible: Array.isArray(d.addresses) && d.addresses.length > 0
        text: root.tr("manager.addresses").arg(Array.isArray(d.addresses) ? d.addresses.join(", ") : "")
      }

      Header { text: root.tr("manager.deviceId") }
      TextEdit {
        width: parent.width
        readOnly: true
        selectByMouse: true
        textFormat: TextEdit.PlainText
        text: String(d.id)
        color: root.foreground
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: TextEdit.WrapAnywhere
      }
      Act {
        text: root.tr("manager.copyId")
        onClicked: { sync.copy(root.device.id); sync.actionStatus = root.tr("pair.copied") }
      }

      Header { text: root.tr("manager.deviceFolders") }
      Message { visible: folders.length === 0; text: root.tr("manager.deviceFoldersNone") }
      Repeater {
        model: folders
        Line {
          required property var modelData
          glyph: Model.folderGlyph(modelData)
          title: Model.folderTitle(modelData)
          meta: Model.folderMeta(modelData, root.tr, root.fmt)
          Small {
            iconText: Model.GLYPHS.unshare
            tooltipText: root.tr("manager.unshareFolder")
            onClicked: sync.unshare(modelData.id, root.device.id)
          }
        }
      }

      Header { visible: others.length > 0; text: root.tr("manager.shareFolder") }
      Repeater {
        model: others
        Line {
          required property var modelData
          glyph: Model.folderGlyph(modelData)
          glyphColor: root.dim
          title: Model.folderTitle(modelData)
          meta: Model.folderMeta(modelData, root.tr, root.fmt)
          Small {
            iconText: Model.GLYPHS.add
            tooltipText: root.tr("manager.shareFolderTip")
            onClicked: sync.share(modelData.id, root.device.id)
          }
        }
      }

      PanelSeparator { width: parent.width; foreground: root.foreground }
      Message { text: root.tr("manager.revokeHelp") }
      Act {
        text: root.tr("manager.revoke")
        foreground: root.urgent
        onClicked: {
          var id = root.device.id
          root.ask(root.tr("manager.revokeConfirm").arg(root.deviceTitle(root.device, id)), root.tr("manager.revokeButton"),
            function() { sync.revoke(id); root.show("", "") })
        }
      }
    }
  }

  // ------------------------------------------------- an offered folder
  Component {
    id: offeredView
    Column {
      readonly property var o: root.offered || ({})
      spacing: Style.space(10)

      PanelHero {
        width: parent.width
        title: o.label || o.id
        meta: root.tr("manager.offeredBy").arg(Model.deviceName(o.device, root.ov.devices))
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component {
          Text {
            text: Model.GLYPHS.offered
            color: root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.display
          }
        }
      }
      Message { text: root.tr("manager.offeredHelp") }
      TextField {
        id: offeredPath
        width: parent.width
        text: Model.suggestedPath(o.label, o.id)
        foreground: root.foreground
        font.family: root.fontFamily
        onAccepted: accept.clicked()
      }
      Act {
        id: accept
        text: root.tr("action.accept")
        enabled: !sync.busy && offeredPath.text.trim() !== ""
        onClicked: {
          var id = root.offered.id
          sync.acceptOffered(root.offered, offeredPath.text)
          root.show("folder", id)
        }
      }

      PanelSeparator { width: parent.width; foreground: root.foreground }
      Message { text: root.tr("manager.ignoreHelp").arg(Model.CLI + " folder add " + o.id) }
      Act {
        text: root.tr("manager.ignore")
        onClicked: {
          var folder = root.offered
          root.ask(root.tr("manager.ignoreConfirm").arg(Model.folderTitle(folder)), root.tr("manager.ignoreButton"),
            function() { sync.ignoreOffered(folder); root.show("", "") })
        }
      }
    }
  }

  // ---------------------------------------------------------- new folder
  Component {
    id: newFolderView
    Column {
      id: form
      property string type: "sendreceive"
      property var chosen: []
      spacing: Style.space(10)

      function toggle(id) {
        form.chosen = Model.contains(form.chosen, id)
          ? form.chosen.filter(function(x) { return x !== id })
          : form.chosen.concat([id])
      }

      PanelHero {
        width: parent.width
        title: root.tr("manager.newFolder")
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component {
          Text {
            text: Model.GLYPHS.folder
            color: root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.display
          }
        }
      }
      Message { text: root.tr("manager.newFolderHelp") }

      TextField {
        id: newPath
        width: parent.width
        placeholderText: root.tr("manager.path")
        foreground: root.foreground
        font.family: root.fontFamily
      }
      TextField {
        id: newLabel
        width: parent.width
        placeholderText: newPath.text.trim() !== ""
          ? root.tr("manager.nameDefault").arg(Model.labelFromPath(newPath.text))
          : root.tr("manager.name")
        foreground: root.foreground
        font.family: root.fontFamily
      }

      Header { text: root.tr("manager.type") }
      ButtonGroup {
        options: Model.FOLDER_TYPES.map(function(t) { return { value: t, label: root.typeLabel(t) } })
        value: form.type
        foreground: root.foreground
        background: root.background
        fontFamily: root.fontFamily
        onChanged: function(value) { form.type = value }
      }
      Message { text: root.tr("manager.typeHelp." + form.type) }

      Header { text: root.tr("manager.devices") }
      Message { visible: root.ov.devices.length === 0; text: root.tr("manager.noDevice") }
      Repeater {
        model: root.ov.devices
        Toggle {
          required property var modelData
          width: form.width
          label: root.deviceTitle(modelData, modelData.id)
          description: Model.deviceMeta(modelData, root.now, root.tr, root.fmt)
          checked: Model.contains(form.chosen, modelData.id)
          foreground: root.foreground
          fontFamily: root.fontFamily
          onClicked: form.toggle(modelData.id)
        }
      }

      Act {
        text: root.tr("manager.create")
        enabled: !sync.busy && newPath.text.trim() !== ""
        onClicked: {
          var id = sync.createFolder(newPath.text, newLabel.text, form.type, form.chosen)
          if (id) root.show("folder", id)
        }
      }
    }
  }

  // -------------------------------------------------------------- pairing
  Component {
    id: pairView
    Column {
      id: pairForm
      property bool untrusted: false
      property var grant: []
      readonly property var grantable: root.ov.folders.filter(function(f) { return f.type !== "vault" })
      readonly property int remaining: sync.offer ? Model.remainingSeconds(sync.offer.expires, root.now) : 0
      spacing: Style.space(10)

      function toggle(id) {
        pairForm.grant = Model.contains(pairForm.grant, id)
          ? pairForm.grant.filter(function(x) { return x !== id })
          : pairForm.grant.concat([id])
      }

      PanelHero {
        width: parent.width
        title: root.tr("manager.addDevice")
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component {
          Text {
            text: Model.GLYPHS.pair
            color: root.foreground
            font.family: root.fontFamily
            font.pixelSize: Style.font.display
          }
        }
      }

      Header { text: root.tr("manager.trust") }
      ButtonGroup {
        options: [
          { value: "trusted", label: root.tr("manager.trusted") },
          { value: "untrusted", label: root.tr("manager.untrusted") }
        ]
        value: pairForm.untrusted ? "untrusted" : "trusted"
        foreground: root.foreground
        background: root.background
        fontFamily: root.fontFamily
        onChanged: function(value) { pairForm.untrusted = value === "untrusted" }
      }
      Message { text: pairForm.untrusted ? root.tr("manager.untrustedHelp") : root.tr("manager.trustedHelp") }

      Header { visible: pairForm.grantable.length > 0; text: root.tr("manager.grant") }
      Repeater {
        model: pairForm.grantable
        Toggle {
          required property var modelData
          width: pairForm.width
          label: Model.folderTitle(modelData)
          description: modelData.path || ""
          checked: Model.contains(pairForm.grant, modelData.id)
          foreground: root.foreground
          fontFamily: root.fontFamily
          onClicked: pairForm.toggle(modelData.id)
        }
      }

      Act {
        visible: !sync.offer
        text: root.tr("manager.showCode")
        enabled: !sync.busy
        onClicked: sync.pair(pairForm.untrusted, pairForm.grant)
      }

      Column {
        visible: !!sync.offer
        width: parent.width
        spacing: Style.space(8)
        Message { text: root.tr("pair.scan") }
        QrCode {
          offer: sync.offer
          faded: pairForm.remaining <= 0
        }
        TextEdit {
          width: parent.width
          readOnly: true
          selectByMouse: true
          textFormat: TextEdit.PlainText
          text: sync.offer ? sync.offer.payload : ""
          color: root.foreground
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          wrapMode: TextEdit.WrapAnywhere
        }
        Message {
          text: pairForm.remaining > 0
            ? root.tr("pair.expires").arg(Model.formatCountdown(pairForm.remaining))
            : root.tr("pair.expired")
          color: pairForm.remaining > 0 ? root.dim : root.urgent
        }
        Flow {
          width: parent.width
          spacing: Style.space(8)
          Act {
            text: root.tr("pair.copy")
            onClicked: { sync.copy(sync.offer.payload); sync.actionStatus = root.tr("pair.copied") }
          }
          Act {
            text: root.tr("pair.cancel")
            onClicked: sync.cancelPairing()
          }
        }
      }

      PanelSeparator { width: parent.width; foreground: root.foreground }
      Header { text: root.tr("manager.headless") }
      Message { text: root.tr("manager.headlessHelp").arg(Model.CLI) }
      TextField {
        id: joinText
        width: parent.width
        placeholderText: root.tr("manager.joinPlaceholder")
        foreground: root.foreground
        font.family: root.fontFamily
        onAccepted: adopt.clicked()
      }
      Act {
        id: adopt
        text: root.tr("manager.adopt")
        enabled: !sync.busy && joinText.text.trim() !== ""
        onClicked: {
          if (sync.adopt(joinText.text, pairForm.untrusted, pairForm.grant)) joinText.text = ""
          else sync.lastError = root.tr("manager.badJoin")
        }
      }
    }
  }

  // ========================================================= components

  component Message: Text {
    width: parent ? parent.width : 0
    textFormat: Text.PlainText
    color: root.dim
    font.family: root.fontFamily
    font.pixelSize: Style.font.bodySmall
    wrapMode: Text.Wrap
  }

  component Header: PanelSectionHeader {
    width: parent ? parent.width : 0
    foreground: root.foreground
    fontFamily: root.fontFamily
  }

  // Entry: a row of the list, chosen with a click.
  component Entry: CursorSurface {
    id: entry
    property string glyph: ""
    property color glyphColor: root.foreground
    property string title: ""
    property string meta: ""
    property bool selected: false
    signal clicked()

    width: parent ? parent.width : 0
    foreground: root.foreground
    hasCursor: entryMouse.containsMouse
    current: selected
    implicitHeight: entryTexts.implicitHeight + Style.spacing.rowPaddingX

    RowLayout {
      anchors.fill: parent
      anchors.leftMargin: Style.space(10)
      anchors.rightMargin: Style.space(8)
      spacing: Style.space(8)

      Text {
        text: entry.glyph
        color: entry.glyphColor
        font.family: root.fontFamily
        font.pixelSize: Style.font.icon
        Layout.alignment: Qt.AlignVCenter
      }
      ColumnLayout {
        id: entryTexts
        Layout.fillWidth: true
        spacing: Style.space(1)
        Text {
          Layout.fillWidth: true
          textFormat: Text.PlainText
          text: entry.title
          color: root.foreground
          font.family: root.fontFamily
          font.pixelSize: Style.font.body
          elide: Text.ElideRight
        }
        Text {
          Layout.fillWidth: true
          visible: text !== ""
          textFormat: Text.PlainText
          text: entry.meta
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          elide: Text.ElideRight
        }
      }
    }

    MouseArea {
      id: entryMouse
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: entry.clicked()
    }
  }

  // Line: a row of the detail, with small action buttons at the end.
  component Line: Item {
    id: line
    property string glyph: ""
    property color glyphColor: root.foreground
    property string title: ""
    property string meta: ""
    default property alias actions: lineActions.data

    width: parent ? parent.width : 0
    implicitHeight: Math.max(lineTexts.implicitHeight, lineActions.implicitHeight) + Style.space(8)

    RowLayout {
      anchors.fill: parent
      anchors.leftMargin: Style.space(4)
      spacing: Style.space(8)

      Text {
        text: line.glyph
        color: line.glyphColor
        font.family: root.fontFamily
        font.pixelSize: Style.font.icon
        Layout.alignment: Qt.AlignVCenter
      }
      ColumnLayout {
        id: lineTexts
        Layout.fillWidth: true
        spacing: Style.space(1)
        Text {
          Layout.fillWidth: true
          textFormat: Text.PlainText
          text: line.title
          color: root.foreground
          font.family: root.fontFamily
          font.pixelSize: Style.font.body
          elide: Text.ElideMiddle
        }
        Text {
          Layout.fillWidth: true
          visible: text !== ""
          textFormat: Text.PlainText
          text: line.meta
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          wrapMode: Text.Wrap
        }
      }
      RowLayout {
        id: lineActions
        spacing: Style.space(2)
        Layout.alignment: Qt.AlignVCenter
      }
    }
  }

  component Small: PanelActionButton {
    foreground: root.foreground
    fontFamily: root.fontFamily
    enabled: !sync.busy
  }

  component Act: Button {
    foreground: root.foreground
    fontFamily: root.fontFamily
    bordered: true
    enabled: !sync.busy
  }
}
