import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import qs.Commons
import qs.Commons as Commons
import qs.Ui
import "Model.js" as Model

// Bar icon (state and problem count) and its panel: problems with their
// actions, folders, offered folders, devices, pairing by QR code and adding
// a folder. The rest of the management is in its own window (Manager.qml).
Panel {
  id: root
  moduleName: "fr.rvier.hlekkr"
  ipcTarget: "fr.rvier.hlekkr"
  manageIpc: false

  readonly property color foreground: bar ? bar.foreground : Commons.Color.foreground
  readonly property color urgent: bar ? bar.urgent : Commons.Color.urgent
  readonly property color dim: Qt.darker(foreground, 1.55)
  readonly property string fontFamily: bar ? bar.fontFamily : Style.font.family
  readonly property var ov: sync.overview
  property double now: Date.now()

  // The places typed for the offered folders, by their ID: the rows are made
  // anew each time the list changes.
  property var typedPaths: ({})
  property string copiedCode: ""

  function tr(key, fallback) { return catalog.t(key) || fallback || key }

  // openManager shows the management window (Manager.qml), on the same
  // socket as this panel.
  function openManager() {
    root.close()
    if (root.bar && root.bar.shell) root.bar.shell.summon(root.moduleName, JSON.stringify({ socket: sync.socket }))
  }
  function fmt(v, d) { return Commons.I18n.formatNumber(v, d) }

  readonly property string stateText: {
    switch (sync.syncState) {
    case "offline": return tr("state.offline")
    case "silent": return tr("state.silent")
    case "problem": return catalog.tn("state.problem", sync.problemCount).arg(fmt(sync.problemCount))
    case "syncing": return tr("state.syncing")
    }
    return tr("state.ok")
  }

  implicitWidth: button.implicitWidth
  implicitHeight: button.implicitHeight

  onOpenedChanged: {
    sync.panelOpen = opened
    if (opened) Qt.callLater(function() { if (panel.loadedContent) panel.loadedContent.forceActiveFocus() })
    else leave()
  }

  // leave: no question and no pairing code stays behind a panel that is gone,
  // but for a code that was copied: the click that pastes it somewhere is what
  // closes the panel.
  function leave() {
    if (panel.loadedContent) panel.loadedContent.question.opened = false
    if (!sync.offer || sync.offer.payload !== copiedCode) sync.dropCode()
  }

  Commons.Translations {
    id: catalog
    directory: Qt.resolvedUrl("i18n")
  }

  Service {
    id: sync
    settings: root.settings
    strings: catalog
  }

  Timer {
    interval: 1000
    repeat: true
    running: root.opened
    onTriggered: root.now = Date.now()
  }

  ShellIpc {
    target: root.ipcTarget
    function open(): void { root.open() }
    function close(): void { root.close() }
    function show(): void { root.open() }
    function hide(): void { root.close() }
    function toggle(): void { root.toggle() }
    function refresh(): string { sync.refresh(); return "ok" }
    function pair(): string { root.open(); sync.showCode(false); return "ok" }
    // status answers in English for scripts: state and problem count.
    function status(): string { return sync.syncState + " " + sync.problemCount }
  }

  BarIconButton {
    id: button
    anchors.fill: parent
    bar: root.bar
    text: Model.barGlyph(sync.syncState)
    labelText: sync.problemCount > 0 ? root.fmt(sync.problemCount) : ""
    active: sync.hasErrors
    dimmed: !sync.online
    tooltipText: root.stateText
    onPressed: function(code) {
      if (code === Qt.RightButton) sync.refresh()
      else root.toggle()
    }

    NumberAnimation on textRotation {
      running: sync.syncState === "syncing"
      from: 0; to: 360
      duration: 1600
      loops: Animation.Infinite
      onRunningChanged: if (!running) button.textRotation = 0
    }
  }

  KeyboardPanel {
    id: panel
    anchorItem: button
    owner: root
    bar: root.bar
    open: root.opened
    focusTarget: panel.loadedContent
    contentWidth: panel.fittedContentWidth(Style.space(400))
    contentHeight: panel.fittedContentHeight(panel.loadedContentHeight, Style.space(640))

    content: PanelKeyCatcher {
      id: keyCatcher
      property alias question: question
      implicitHeight: column.implicitHeight + panelFlick.anchors.bottomMargin
      anchors.fill: parent
      onCloseRequested: root.close()
      onTabRequested: function(direction) { root.switchPanel(direction) }
      onTextKey: function(t) {
        if (t === "r" || t === "R") sync.refresh()
        else if ((t === "p" || t === "P") && !sync.busy) sync.showCode(false)
        else if (t === "m" || t === "M") root.openManager()
      }

      Flickable {
        id: panelFlick
        anchors.fill: parent
        anchors.bottomMargin: report.visible ? report.height + Style.space(8) : 0
        contentWidth: width
        contentHeight: column.implicitHeight
        clip: true
        boundsBehavior: Flickable.StopAtBounds
        interactive: contentHeight > height
        ScrollBar.vertical: ScrollBar { policy: ScrollBar.AsNeeded }

        Column {
          id: column
          width: panelFlick.width
          spacing: Style.space(12)

          PanelHero {
            width: parent.width
            title: root.tr("title")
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

          Act {
            visible: sync.online
            width: parent.width
            text: root.tr("manager.open")
            iconText: Model.GLYPHS.manage
            onClicked: root.openManager()
          }

          // ---------------------------------------------------- problems
          Section {
            visible: sync.problemCount > 0
            title: root.tr("section.problems")
            Repeater {
              model: sync.online ? Model.shownProblems(root.ov.status.problems) : []
              ProblemRow { required property var modelData; problem: modelData; width: parent.width }
            }
          }

          // ----------------------------------------------------- offered
          Section {
            visible: sync.online && root.ov.status.offered.length > 0
            title: root.tr("section.offered")
            Repeater {
              model: sync.online ? root.ov.status.offered : []
              OfferedRow { required property var modelData; folder: modelData; width: parent.width }
            }
          }

          // ----------------------------------------------------- folders
          Section {
            visible: sync.online
            title: root.tr("section.folders")
            Message { visible: root.ov.folders.length === 0; text: root.tr("folders.none") }
            Repeater {
              model: sync.online ? root.ov.folders : []
              FolderRow { required property var modelData; folder: modelData; width: parent.width }
            }
            AddFolderRow { width: parent.width }
          }

          // ----------------------------------------------------- devices
          Section {
            visible: sync.online
            title: root.tr("section.devices")
            Message { visible: root.ov.devices.length === 0; text: root.tr("devices.none") }
            Repeater {
              model: sync.online ? root.ov.devices : []
              DeviceRow { required property var modelData; device: modelData; width: parent.width }
            }
          }

          // ----------------------------------------------------- pairing
          PairBlock {
            visible: sync.online
            width: parent.width
          }
        }
      }

      // Under the rows, always in sight, and without moving them.
      Report {
        id: report
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.bottom: parent.bottom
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
        keyboard: keyCatcher
        foreground: root.foreground
        fontFamily: root.fontFamily
      }
    }
  }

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

  component Act: Button {
    foreground: root.foreground
    fontFamily: root.fontFamily
    opacity: enabled ? 1 : 0.5
  }

  component Section: Column {
    property string title: ""
    width: parent.width
    spacing: Style.space(6)

    PanelSeparator { foreground: root.foreground }
    PanelSectionHeader {
      text: parent.title
      foreground: root.foreground
      fontFamily: root.fontFamily
    }
  }

  // Row is the common layout: glyph, two lines of text, actions.
  component Row2: CursorSurface {
    id: row
    property string glyph: ""
    property color glyphColor: root.foreground
    property string title: ""
    property string meta: ""
    property color metaColor: root.dim
    default property alias actions: actionRow.data

    foreground: root.foreground
    implicitHeight: Math.max(texts.implicitHeight, actionRow.implicitHeight) + Style.spacing.rowPaddingX

    RowLayout {
      anchors.fill: parent
      anchors.leftMargin: Style.space(10)
      anchors.rightMargin: Style.space(6)
      spacing: Style.space(8)

      Symbol {
        text: row.glyph
        color: row.glyphColor
        font.pixelSize: Style.font.icon
        Layout.alignment: Qt.AlignVCenter
      }

      ColumnLayout {
        id: texts
        Layout.fillWidth: true
        spacing: Style.space(1)
        Text {
          Layout.fillWidth: true
          textFormat: Text.PlainText
          text: row.title
          color: root.foreground
          font.family: root.fontFamily
          font.pixelSize: Style.font.body
          elide: Text.ElideMiddle
        }
        Text {
          Layout.fillWidth: true
          visible: text !== ""
          textFormat: Text.PlainText
          text: row.meta
          color: row.metaColor
          font.family: root.fontFamily
          font.pixelSize: Style.font.caption
          wrapMode: Text.Wrap
          maximumLineCount: 3
          elide: Text.ElideRight
        }
      }

      RowLayout {
        id: actionRow
        spacing: Style.space(2)
        Layout.alignment: Qt.AlignVCenter
      }
    }
  }

  component Action: PanelActionButton {
    foreground: root.foreground
    fontFamily: root.fontFamily
    enabled: !sync.busy
  }

  component ProblemRow: Row2 {
    property var problem: ({})
    glyph: problem.level === "error" ? Model.GLYPHS.error : Model.GLYPHS.warning
    glyphColor: problem.level === "error" ? root.urgent : root.foreground
    title: Model.problemHeading(problem, root.ov.devices, root.tr, root.fmt)
    meta: Model.problemMeta(problem, root.now, root.tr, root.fmt)

    Repeater {
      // An action shown by the desktop application needs it installed.
      model: Model.problemActions(problem).filter(function(a) { return !a.view || sync.hasApp })
      Action {
        required property var modelData
        iconText: modelData.glyph
        tooltipText: root.tr(modelData.tip)
        onClicked: {
          if (modelData.view) {
            root.close()
            sync.openView(modelData.view)
          } else if (modelData.args) {
            sync.run(modelData.args, { name: Model.named(root.tr(modelData.tip), Model.problemWhere(problem, root.ov.devices)) })
          } else if (modelData.id === "giveUp") {
            panel.loadedContent.question.askGiveUp(problem)
          } else {
            panel.loadedContent.question.askDeletions(problem.folder)
          }
        }
      }
    }
  }

  component FolderRow: Row2 {
    property var folder: ({})
    glyph: Model.folderGlyph(folder)
    glyphColor: folder.state === "error" ? root.urgent : root.foreground
    title: Model.folderTitle(folder)
    meta: Model.folderMeta(folder, root.tr, root.fmt)

    Action {
      iconText: Model.GLYPHS.open
      tooltipText: root.tr("action.open")
      enabled: true
      onClicked: sync.openFolder(folder)
    }
    Action {
      iconText: folder.paused ? Model.GLYPHS.resume : Model.GLYPHS.pause
      tooltipText: folder.paused ? root.tr("action.resume") : root.tr("action.pause")
      onClicked: sync.setPaused(folder, !folder.paused)
    }
  }

  component OfferedRow: Column {
    id: offered
    property var folder: ({})
    spacing: Style.space(4)

    function accept() {
      if (acceptButton.enabled) acceptance.send(Model.acceptArgs(offered.folder.id, offeredPath.text))
    }

    Submission {
      id: acceptance
      service: sync
      name: Model.named(root.tr("action.accept"), Model.folderTitle(offered.folder))
      onAccepted: sync.say(root.tr("done"))
    }

    Row2 {
      width: parent.width
      glyph: Model.GLYPHS.folder
      title: Model.folderTitle(offered.folder)
      meta: Model.deviceName(offered.folder.device, root.ov.devices)
    }
    RowLayout {
      width: parent.width
      spacing: Style.space(6)
      TextField {
        id: offeredPath
        Layout.fillWidth: true
        foreground: root.foreground
        font.family: root.fontFamily
        // The place to suggest is given once, and never over what was typed.
        Component.onCompleted: text = offered.folder.id in root.typedPaths ? root.typedPaths[offered.folder.id]
          : Model.suggestedPath(offered.folder.label, offered.folder.id)
        onTextEdited: root.typedPaths[offered.folder.id] = text
        onAccepted: offered.accept()
      }
      Action {
        id: acceptButton
        iconText: Model.GLYPHS.confirm
        tooltipText: root.tr("action.accept")
        enabled: !sync.busy && offeredPath.text.trim() !== ""
        onClicked: offered.accept()
      }
    }
    Refusal { form: acceptance }
  }

  component AddFolderRow: Column {
    id: adding
    spacing: Style.space(4)

    function submit() {
      if (addButton.enabled) addition.send(Model.addFolderArgs(newPath.text, "", "sendreceive", [], Model.randomTail()))
    }

    Submission {
      id: addition
      service: sync
      name: Model.named(root.tr("addFolder.button"), newPath.text)
      onAccepted: {
        newPath.text = ""
        sync.say(root.tr("done"))
      }
    }

    RowLayout {
      width: parent.width
      spacing: Style.space(6)
      TextField {
        id: newPath
        Layout.fillWidth: true
        readOnly: addition.waiting
        placeholderText: root.tr("addFolder.path")
        foreground: root.foreground
        font.family: root.fontFamily
        onAccepted: adding.submit()
      }
      Action {
        id: addButton
        iconText: Model.GLYPHS.add
        tooltipText: root.tr("addFolder.button")
        enabled: !sync.busy && newPath.text.trim() !== ""
        onClicked: adding.submit()
      }
    }
    Refusal { form: addition }
  }

  component DeviceRow: Row2 {
    property var device: ({})
    glyph: device.connected ? Model.GLYPHS.device : Model.GLYPHS.deviceOff
    glyphColor: device.problem ? root.urgent : (device.connected ? root.foreground : root.dim)
    title: Model.deviceTitle(device)
    meta: Model.deviceMeta(device, root.now, root.tr, root.fmt) + (device.problem ? " · " + device.problem : "")
  }

  component PairBlock: Column {
    spacing: Style.space(10)

    PanelSeparator { foreground: root.foreground }

    RowLayout {
      visible: !sync.offer
      width: parent.width
      spacing: Style.space(8)
      Act {
        Layout.fillWidth: true
        text: root.tr("pair.button")
        iconText: Model.GLYPHS.pair
        enabled: !sync.busy
        onClicked: sync.showCode(false)
      }
      Act {
        text: root.tr("pair.untrusted")
        enabled: !sync.busy
        onClicked: sync.showCode(true)
      }
    }

    Column {
      id: offerView
      visible: !!sync.offer
      width: parent.width
      spacing: Style.space(8)
      readonly property int remaining: sync.offer ? Model.remainingSeconds(sync.offer.expires, root.now) : 0

      Message {
        text: root.tr("pair.scan")
        horizontalAlignment: Text.AlignHCenter
      }

      QrCode {
        anchors.horizontalCenter: parent.horizontalCenter
        offer: sync.offer
        faded: offerView.remaining <= 0
      }

      TextEdit {
        width: parent.width
        readOnly: true
        selectByMouse: true
        text: sync.offer ? sync.offer.payload : ""
        color: root.foreground
        font.family: root.fontFamily
        font.pixelSize: Style.font.caption
        wrapMode: TextEdit.WrapAnywhere
        horizontalAlignment: Text.AlignHCenter
      }

      Message {
        horizontalAlignment: Text.AlignHCenter
        text: offerView.remaining > 0
          ? root.tr("pair.expires").arg(Model.formatCountdown(offerView.remaining))
          : root.tr("pair.expired")
        color: offerView.remaining > 0 ? root.dim : root.urgent
      }

      RowLayout {
        anchors.horizontalCenter: parent.horizontalCenter
        spacing: Style.space(8)
        Act {
          text: root.tr("pair.copy")
          onClicked: {
            root.copiedCode = sync.offer.payload
            sync.copy(root.copiedCode)
          }
        }
        Act {
          text: root.tr("pair.cancel")
          onClicked: sync.dropCode()
        }
      }
    }
  }
}
