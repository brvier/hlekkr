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

  property double now: Date.now()

  readonly property color foreground: Commons.Color.foreground
  readonly property color background: Commons.Color.background
  readonly property color urgent: Commons.Color.urgent
  readonly property color dim: Util.alpha(foreground, 0.62)
  readonly property color rule: Util.alpha(foreground, 0.12)
  readonly property string fontFamily: Style.font.family
  readonly property var ov: sync.overview
  readonly property string pluginId: (manifest && manifest.id) || "fr.rvier.hlekkr"

  readonly property var folder: view === "folder" ? Model.byId(ov.folders, viewId) : null
  readonly property var device: view === "device" ? Model.byId(ov.devices, viewId) : null

  readonly property string stateText: {
    switch (sync.syncState) {
    case "offline": return tr("state.offline")
    case "silent": return tr("state.silent")
    case "problem": return catalog.tn("state.problem", sync.problemCount).arg(fmt(sync.problemCount))
    case "syncing": return tr("state.syncing")
    }
    return tr("state.ok")
  }

  function tr(key, fallback) { return catalog.t(key) || fallback || key }
  function fmt(v, d) { return Commons.I18n.formatNumber(v, d) }

  // show opens a view, made anew each time, so that nothing typed for one
  // folder stays for the next. The one on show stays as it is, with what is
  // typed in it.
  function show(kind, id) {
    if (kind === view && (id || "") === viewId) return
    view = ""
    viewId = id || ""
    view = kind
    detailFlick.contentY = 0
  }

  function deviceTitle(d, id) {
    return d ? Model.deviceTitle(d) : Model.shortId(id)
  }

  function typeLabel(type) {
    return tr("type." + type, type)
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

  // Host-initiated close (shell hide): it already knows. No question and no
  // pairing code stays behind a window that is gone.
  function close() {
    closingFromHost = true
    window.visible = false
    closingFromHost = false
    opened = false
    question.opened = false
    sync.dropCode()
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
        anchors.bottomMargin: Style.space(16) + (report.visible ? report.height + Style.space(8) : 0)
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
                Symbol { text: Model.barGlyph(sync.syncState); color: sync.hasErrors ? root.urgent : root.foreground }
              }
            }

            Message {
              visible: sync.loaded && !sync.online
              text: root.tr(sync.silent ? "state.silentHelp" : "state.offlineHelp").arg(Model.CLI.replace("ctl", "d"))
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

            // Only hidden while the daemon is away: what is typed in a form
            // is still there when it is back.
            Loader {
              width: parent.width
              visible: sync.online
              sourceComponent: {
                switch (root.view) {
                case "folder": return root.folder ? folderView : goneView
                case "device": return root.device ? deviceView : goneView
                case "offered": return offeredView
                case "new-folder": return newFolderView
                case "pair": return pairView
                }
                return emptyView
              }
            }
          }
        }
      }

      Report {
        id: report
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.bottom: parent.bottom
        anchors.margins: Style.space(16)
        service: sync
        foreground: root.foreground
        dim: root.dim
        urgent: root.urgent
        fontFamily: root.fontFamily
      }

      Question {
        id: question
        anchors.fill: parent
        z: 10
        service: sync
        keyboard: keys
        background: root.background
        foreground: root.foreground
        fontFamily: root.fontFamily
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
      readonly property var conflicts: Model.firstOf(f.conflicts || [])
      readonly property var errors: Model.firstOf(f.errors || [])
      spacing: Style.space(10)

      function resolve(name, keep, label) {
        sync.run(Model.resolveArgs(root.folder.id, name, keep), { name: Model.named(label, Model.clean(name)) })
      }

      PanelHero {
        width: parent.width
        title: Model.folderTitle(f)
        meta: Model.folderMeta(f, root.tr, root.fmt)
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component {
          Symbol { text: Model.folderGlyph(root.folder); color: root.folder && root.folder.state === "error" ? root.urgent : root.foreground }
        }
      }

      Message { text: Model.clean(f.path); color: root.foreground }
      Message { text: root.tr("manager.folderInfo").arg(f.id).arg(root.typeLabel(f.type)) }
      Message { visible: (f.receiveOnlyChanges || 0) > 0; text: root.tr("manager.typeHelp.receiveonly") }

      Flow {
        width: parent.width
        spacing: Style.space(8)
        Act {
          text: root.tr("action.open")
          enabled: true
          onClicked: sync.openFolder(root.folder)
        }
        Act {
          text: root.tr("action.rescan")
          onClicked: sync.run(["rescan", root.folder.id], { name: Model.named(text, Model.folderTitle(root.folder)) })
        }
        Act {
          text: root.folder.paused ? root.tr("action.resume") : root.tr("action.pause")
          onClicked: sync.setPaused(root.folder, !root.folder.paused)
        }
        Act {
          text: root.tr("manager.stop")
          onClicked: {
            var id = root.folder.id
            question.ask(root.tr("manager.stopConfirm").arg(Model.folderTitle(root.folder)), root.tr("manager.stopButton"),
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
          onClicked: question.askDeletions(root.folder.id)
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

      Header { visible: conflicts.shown.length > 0; text: root.tr("manager.conflicts") }
      Repeater {
        model: conflicts.shown
        Line {
          id: conflict
          required property string modelData
          readonly property bool alone: (f.originalsGone || []).indexOf(modelData) >= 0
          glyph: Model.GLYPHS.warning
          title: Model.clean(modelData)
          meta: alone ? root.tr("conflict.alone") : ""
          Repeater {
            model: Model.conflictChoices(conflict.alone)
            Small {
              required property var modelData
              iconText: modelData.glyph
              tooltipText: root.tr(modelData.tip)
              onClicked: resolve(conflict.modelData, modelData.id, tooltipText)
            }
          }
        }
      }
      Message { visible: conflicts.more > 0; text: Model.moreText(conflicts.more, root.tr, root.fmt) }

      Header { visible: errors.shown.length > 0; text: root.tr("manager.errors") }
      Repeater {
        model: errors.shown
        Line {
          required property var modelData
          glyph: Model.GLYPHS.error
          glyphColor: root.urgent
          title: Model.clean(modelData.name)
          meta: Model.clean(modelData.message)
        }
      }
      Message { visible: errors.more > 0; text: Model.moreText(errors.more, root.tr, root.fmt) }
    }
  }

  // ------------------------------------------------------------ a device
  Component {
    id: deviceView
    Column {
      readonly property var d: root.device || ({})
      readonly property var folders: Model.deviceFolders(d.id, root.ov.folders)
      readonly property var others: Model.deviceFolders(d.id, root.ov.folders, false)
      readonly property string hereOnly: Model.hereOnly(root.ov.status, d.id, root.tr)
      spacing: Style.space(10)

      PanelHero {
        width: parent.width
        title: root.deviceTitle(d, d.id)
        meta: Model.deviceMeta(d, root.now, root.tr, root.fmt)
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component {
          Symbol { text: root.device && root.device.connected ? Model.GLYPHS.device : Model.GLYPHS.deviceOff }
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
        enabled: true
        onClicked: sync.copy(root.device.id)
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
      Message { text: hereOnly || root.tr("manager.revokeHelp") }
      Act {
        text: root.tr(hereOnly ? "manager.revokeHere" : "manager.revoke")
        foreground: root.urgent
        onClicked: {
          var id = root.device.id
          var words = root.tr(hereOnly ? "manager.revokeHereConfirm" : "manager.revokeConfirm")
          question.ask(Model.fill(words, root.deviceTitle(root.device, id), hereOnly), root.tr("manager.revokeButton"),
            function() { sync.revoke(id); root.show("", "") })
        }
      }
    }
  }

  // ------------------------------------------------- an offered folder
  Component {
    id: offeredView
    Column {
      id: offer
      readonly property var proposal: Model.byId(root.ov.status.offered, root.viewId)
      readonly property var o: proposal || ({ id: root.viewId })
      spacing: Style.space(10)

      function accept() {
        if (acceptButton.enabled) acceptance.send(Model.acceptArgs(offer.o.id, offeredPath.text))
      }

      // The place to suggest is given once: what is typed over it is the
      // person's, whatever the daemon says in the meantime.
      Component.onCompleted: offeredPath.text = Model.suggestedPath(offer.o.label, offer.o.id)

      Submission {
        id: acceptance
        service: sync
        name: Model.named(root.tr("action.accept"), Model.folderTitle(offer.o))
        onAccepted: root.show("folder", root.viewId)
      }

      PanelHero {
        width: parent.width
        title: Model.folderTitle(offer.o)
        meta: offer.proposal ? root.tr("manager.offeredBy").arg(Model.deviceName(offer.o.device, root.ov.devices)) : ""
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component { Symbol { text: Model.GLYPHS.offered } }
      }
      Message { text: root.tr(offer.proposal ? "manager.offeredHelp" : "manager.gone") }
      TextField {
        id: offeredPath
        width: parent.width
        foreground: root.foreground
        font.family: root.fontFamily
        onAccepted: offer.accept()
      }
      Refusal { form: acceptance }
      Act {
        id: acceptButton
        text: root.tr("action.accept")
        enabled: !!offer.proposal && !sync.busy && offeredPath.text.trim() !== ""
        onClicked: offer.accept()
      }

      PanelSeparator { width: parent.width; foreground: root.foreground }
      Message { text: root.tr("manager.ignoreHelp").arg(Model.CLI + " folder add " + offer.o.id) }
      Act {
        text: root.tr("manager.ignore")
        enabled: !!offer.proposal && !sync.busy
        onClicked: {
          var folder = offer.proposal
          question.ask(root.tr("manager.ignoreConfirm").arg(Model.folderTitle(folder)), root.tr("manager.ignoreButton"),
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
      property string newId: ""
      spacing: Style.space(10)

      function toggle(id) {
        form.chosen = Model.contains(form.chosen, id)
          ? form.chosen.filter(function(x) { return x !== id })
          : form.chosen.concat([id])
      }

      function create() {
        var args = Model.addFolderArgs(newPath.text, newLabel.text, form.type, form.chosen, Model.randomTail())
        form.newId = args[2]
        creation.send(args)
      }

      Submission {
        id: creation
        service: sync
        name: Model.named(root.tr("manager.create"), newPath.text)
        onAccepted: root.show("folder", form.newId)
      }

      PanelHero {
        width: parent.width
        title: root.tr("manager.newFolder")
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component { Symbol { text: Model.GLYPHS.folder } }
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
          ? root.tr("manager.nameDefault").arg(Model.unmarked(Model.labelFromPath(newPath.text)))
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

      Refusal { form: creation }
      Act {
        text: root.tr("manager.create")
        enabled: !sync.busy && newPath.text.trim() !== ""
        onClicked: form.create()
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

      function adopt() {
        if (!adoptButton.enabled) return
        var text = Model.joinString(joinText.text)
        if (text !== "") adoption.send(Model.adoptArgs(pairForm.untrusted, pairForm.grant), true, text)
        else adoption.error = root.tr("manager.badJoin")
      }

      // A code opens the group to whoever has it: none stays valid once the
      // view is gone.
      Component.onDestruction: sync.dropCode()

      Submission {
        id: adoption
        service: sync
        name: root.tr("manager.adopt")
        onAccepted: function(reply) {
          var device = {}
          try { device = JSON.parse(reply) || {} } catch (e) {}
          joinText.text = ""
          sync.say(device.name ? Model.fill(root.tr("pair.done"), Model.clean(device.name)) : root.tr("done"))
        }
      }

      PanelHero {
        width: parent.width
        title: root.tr("manager.addDevice")
        foreground: root.foreground
        fontFamily: root.fontFamily
        iconComponent: Component { Symbol { text: Model.GLYPHS.pair } }
      }

      // What a device is given is chosen before its code is shown: a choice
      // made under a code would look like it changes that code.
      Column {
        visible: !sync.offer
        width: parent.width
        spacing: pairForm.spacing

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
            description: Model.clean(modelData.path)
            checked: Model.contains(pairForm.grant, modelData.id)
            foreground: root.foreground
            fontFamily: root.fontFamily
            onClicked: pairForm.toggle(modelData.id)
          }
        }

        Act {
          text: root.tr("manager.showCode")
          onClicked: sync.showCode(pairForm.untrusted, pairForm.grant)
        }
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
            enabled: true
            onClicked: sync.copy(sync.offer.payload)
          }
          Act {
            text: root.tr("pair.cancel")
            enabled: true
            onClicked: sync.dropCode()
          }
        }
      }

      Column {
        visible: !sync.offer
        width: parent.width
        spacing: pairForm.spacing

        PanelSeparator { width: parent.width; foreground: root.foreground }
        Header { text: root.tr("manager.headless") }
        Message { text: root.tr("manager.headlessHelp").arg(Model.CLI) }
        TextField {
          id: joinText
          width: parent.width
          readOnly: adoption.waiting
          placeholderText: root.tr("manager.joinPlaceholder")
          foreground: root.foreground
          font.family: root.fontFamily
          onAccepted: pairForm.adopt()
        }
        Refusal { form: adoption }
        Message { visible: adoption.waiting; text: root.tr("pair.meeting") }
        Act {
          id: adoptButton
          text: root.tr("manager.adopt")
          enabled: !sync.busy && joinText.text.trim() !== ""
          onClicked: pairForm.adopt()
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

  // Refusal: why the daemon did not take a form, next to it.
  component Refusal: Message {
    required property Submission form
    visible: text !== ""
    text: Model.clean(form.error)
    color: root.urgent
  }

  // Symbol: a glyph of the font.
  component Symbol: Text {
    textFormat: Text.PlainText
    color: root.foreground
    font.family: root.fontFamily
    font.pixelSize: Style.font.display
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

      Symbol {
        text: entry.glyph
        color: entry.glyphColor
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

      Symbol {
        text: line.glyph
        color: line.glyphColor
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
    opacity: enabled ? 1 : 0.5
  }
}
