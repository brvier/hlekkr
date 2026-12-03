import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import qs.Commons
import qs.Commons as Commons
import qs.Ui
import "Model.js" as Model

// Bar icon (state and problem count) and its panel: problems with their
// actions, folders, offered folders, devices, pairing by QR code and adding
// a folder.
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

  function tr(key, fallback) { return catalog.t(key) || fallback || key }
  function fmt(v, d) { return Commons.I18n.formatNumber(v, d) }

  readonly property string stateText: {
    switch (sync.syncState) {
    case "offline": return tr("state.offline")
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
    function pair(): string { root.open(); sync.pair(false); return "ok" }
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
    dimmed: sync.syncState === "offline"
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
      implicitHeight: column.implicitHeight
      anchors.fill: parent
      onCloseRequested: root.close()
      onTabRequested: function(direction) { root.switchPanel(direction) }
      onTextKey: function(t) {
        if (t === "r" || t === "R") sync.refresh()
        else if (t === "p" || t === "P") sync.pair(false)
      }

      Flickable {
        id: panelFlick
        anchors.fill: parent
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
              Text {
                text: Model.barGlyph(sync.syncState)
                color: sync.hasErrors ? root.urgent : root.foreground
                font.family: root.fontFamily
                font.pixelSize: Style.font.display
              }
            }
          }

          Message {
            visible: text !== ""
            text: sync.lastError !== "" ? sync.lastError : sync.actionStatus
            color: sync.lastError !== "" ? root.urgent : root.dim
          }

          Message {
            visible: sync.loaded && !sync.online
            text: root.tr("state.offlineHelp").arg(Model.CLI.replace("ctl", "d"))
          }

          // ---------------------------------------------------- problems
          Section {
            visible: sync.problemCount > 0
            title: root.tr("section.problems")
            Repeater {
              model: sync.online ? root.ov.status.problems : []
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

      Text {
        text: row.glyph
        color: row.glyphColor
        font.family: root.fontFamily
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
    title: Model.problemTitle(problem, root.tr) + (Model.problemWhere(problem, root.ov.devices) !== "" ? " — " + Model.problemWhere(problem, root.ov.devices) : "")
    meta: problem.message || ""

    Repeater {
      model: Model.problemActions(problem)
      Action {
        required property var modelData
        iconText: modelData.glyph
        tooltipText: root.tr(modelData.tip)
        onClicked: sync.run(modelData.args)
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

    Row2 {
      width: parent.width
      glyph: Model.GLYPHS.folder
      title: folder.label || folder.id
      meta: Model.deviceName(folder.device, root.ov.devices)
    }
    RowLayout {
      width: parent.width
      spacing: Style.space(6)
      TextField {
        id: offeredPath
        Layout.fillWidth: true
        text: Model.suggestedPath(offered.folder.label, offered.folder.id)
        foreground: root.foreground
        font.family: root.fontFamily
        onAccepted: sync.acceptOffered(offered.folder, text)
      }
      Action {
        iconText: Model.GLYPHS.confirm
        tooltipText: root.tr("action.accept")
        onClicked: sync.acceptOffered(offered.folder, offeredPath.text)
      }
    }
  }

  component AddFolderRow: RowLayout {
    spacing: Style.space(6)
    TextField {
      id: newPath
      Layout.fillWidth: true
      placeholderText: root.tr("addFolder.path")
      foreground: root.foreground
      font.family: root.fontFamily
      onAccepted: { sync.addFolder(text); text = "" }
    }
    Action {
      iconText: Model.GLYPHS.add
      tooltipText: root.tr("addFolder.button")
      enabled: newPath.text.trim() !== "" && !sync.busy
      onClicked: { sync.addFolder(newPath.text); newPath.text = "" }
    }
  }

  component DeviceRow: Row2 {
    property var device: ({})
    glyph: device.connected ? Model.GLYPHS.device : Model.GLYPHS.deviceOff
    glyphColor: device.problem ? root.urgent : (device.connected ? root.foreground : root.dim)
    title: device.name || Model.deviceName(device.id, [])
    meta: Model.deviceMeta(device, root.now, root.tr, root.fmt) + (device.problem ? " — " + device.problem : "")
  }

  component PairBlock: Column {
    spacing: Style.space(10)

    PanelSeparator { foreground: root.foreground }

    RowLayout {
      visible: !sync.offer
      width: parent.width
      spacing: Style.space(8)
      Button {
        Layout.fillWidth: true
        text: root.tr("pair.button")
        iconText: Model.GLYPHS.pair
        foreground: root.foreground
        fontFamily: root.fontFamily
        enabled: !sync.busy
        onClicked: sync.pair(false)
      }
      Button {
        text: root.tr("pair.untrusted")
        foreground: root.foreground
        fontFamily: root.fontFamily
        enabled: !sync.busy
        onClicked: sync.pair(true)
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

      // One native rectangle per dark module, as in the Wi-Fi QR panel: crisp
      // at any scale. Mirroring would make it unreadable.
      Rectangle {
        id: qrCanvas
        readonly property int size: sync.offer ? sync.offer.size : 0
        readonly property int moduleSize: size > 0 ? Math.max(3, Math.floor(Style.space(260) / size)) : 0
        anchors.horizontalCenter: parent.horizontalCenter
        width: size * moduleSize
        height: width
        color: "white"
        radius: Style.cornerRadius
        opacity: offerView.remaining > 0 ? 1 : 0.15

        Grid {
          anchors.fill: parent
          columns: Math.max(1, qrCanvas.size)
          LayoutMirroring.enabled: false
          Repeater {
            model: qrCanvas.size * qrCanvas.size
            Rectangle {
              required property int index
              width: qrCanvas.moduleSize
              height: qrCanvas.moduleSize
              color: sync.offer && sync.offer.rows[Math.floor(index / qrCanvas.size)].charAt(index % qrCanvas.size) === "1" ? "#111111" : "transparent"
            }
          }
        }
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
        Button {
          text: root.tr("pair.copy")
          foreground: root.foreground
          fontFamily: root.fontFamily
          onClicked: { sync.copy(sync.offer.payload); sync.actionStatus = root.tr("pair.copied") }
        }
        Button {
          text: root.tr("pair.cancel")
          foreground: root.foreground
          fontFamily: root.fontFamily
          onClicked: sync.cancelPairing()
        }
      }
    }
  }
}
