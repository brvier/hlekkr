import QtQuick
import QtQuick.Controls
import QtQuick.Controls.Material
import QtQuick.Layouts
import "Model.js" as Model
import "Requests.js" as Requests
import "Icons.js" as Icons

// The window: on the left what the daemon knows (its problems, the folders
// offered to this computer, its folders, the devices of the group), on the
// right the one that is chosen, with what can be done about it. The texts
// and the model are the Omarchy panel's (shell/); the requests go straight
// to the local API (Requests.js).
ApplicationWindow {
    id: win

    width: 1000
    height: 700
    minimumWidth: 720
    minimumHeight: 480
    visible: true
    title: brand.displayName
    color: theme.background

    Material.theme: theme.dark ? Material.Dark : Material.Light
    Material.accent: theme.accent
    Material.background: theme.background
    Material.foreground: theme.foreground
    Material.roundedScale: theme.radius

    // What the right side shows: "folder", "device" or "offered" with
    // viewId; empty when nothing is chosen.
    property string view: ""
    property string viewId: ""
    // A destructive action waiting for confirmation.
    property var pendingAction: null
    // A word about something the window did itself ("Copié").
    property string flash: ""
    // Relative times ("vu il y a 3 min") are drawn against this.
    property double now: Date.now()

    readonly property var overview: Model.parseOverview(JSON.stringify(daemon.overview)).overview
    readonly property var info: overview.status
    readonly property var folderList: overview.folders
    readonly property var deviceList: overview.devices
    readonly property string syncState: Model.barState(overview, daemon.online)
    readonly property string stateText: syncState === "problem"
        ? strings.n("state.problem", Model.problemCount(overview)) : strings.t("state." + syncState)
    readonly property color stateColor: syncState === "ok" ? theme.green
        : syncState === "syncing" ? theme.accent
        : syncState === "offline" ? theme.dim
        : Model.hasErrors(overview) ? theme.red : theme.yellow

    function tr(key) {
        return strings.t(key)
    }

    // fmt writes a number the way the language does, with the decimals it
    // came with (Model.formatBytes rounds before it asks).
    function fmt(value, decimals) {
        var d = decimals
        if (d === undefined) {
            var text = String(value)
            var dot = text.indexOf(".")
            d = dot < 0 ? 0 : text.length - dot - 1
        }
        return Number(value).toLocaleString(Qt.locale(), "f", d)
    }

    function byId(list, id) {
        for (var i = 0; i < list.length; i++)
            if (list[i].id === id) return list[i]
        return null
    }

    // choose shows a folder, a device or an offered folder; the view is made
    // anew each time, so that nothing typed for one stays for the next.
    function choose(kind, id) {
        view = ""
        viewId = id
        view = kind
    }

    // run sends one of Requests.js's requests; done is shown when it succeeds.
    function run(request, done) {
        if (request) daemon.run(request.method, request.path, request.body, done === undefined ? tr("done") : done)
    }

    // ask shows the confirmation dialog for an action that is hard to undo.
    function ask(message, confirmText, action) {
        confirmMessage.text = message
        confirmButton.text = confirmText
        pendingAction = action
        confirm.open()
    }

    function copy(text) {
        clipboard.text = String(text)
        clipboard.selectAll()
        clipboard.copy()
        flash = tr("pair.copied")
        flashTimer.restart()
    }

    Timer { interval: 30000; repeat: true; running: true; onTriggered: win.now = Date.now() }
    Timer { id: flashTimer; interval: 2500; onTriggered: win.flash = "" }
    Binding { target: daemon; property: "watching"; value: win.visible }
    TextEdit { id: clipboard; visible: false }

    Shortcut { sequences: [StandardKey.Quit]; context: Qt.ApplicationShortcut; onActivated: Qt.quit() }
    Shortcut { sequences: [StandardKey.Refresh]; onActivated: daemon.refresh() }
    Shortcut { sequence: "Escape"; onActivated: win.choose("", "") }

    ColumnLayout {
        anchors.fill: parent
        spacing: 0

        // ------------------------------------------------------ the state
        RowLayout {
            Layout.fillWidth: true
            Layout.margins: 20
            spacing: 14

            Rectangle {
                implicitWidth: 44
                implicitHeight: 44
                radius: 22
                color: Qt.rgba(win.stateColor.r, win.stateColor.g, win.stateColor.b, 0.16)
                Glyph { anchors.centerIn: parent; name: Icons.STATES[win.syncState]; color: win.stateColor; size: 24 }
            }
            ColumnLayout {
                Layout.fillWidth: true
                spacing: 2
                Label {
                    Layout.fillWidth: true
                    text: daemon.loaded ? win.stateText : ""
                    font.pixelSize: 20
                    font.weight: Font.DemiBold
                    elide: Text.ElideRight
                }
                Label {
                    Layout.fillWidth: true
                    visible: daemon.online
                    text: (win.info.name || "") + " · " + Model.shortId(win.info.deviceId)
                    color: theme.dim
                    font.pixelSize: 13
                    elide: Text.ElideRight
                }
            }
        }

        Rectangle { Layout.fillWidth: true; implicitHeight: 1; color: theme.rule }

        Item {
            Layout.fillWidth: true
            Layout.fillHeight: true

            // The daemon does not answer: say so, and how to start it.
            ColumnLayout {
                anchors.centerIn: parent
                width: Math.min(parent.width - 80, 520)
                visible: daemon.loaded && !daemon.online
                spacing: 10

                Glyph { Layout.alignment: Qt.AlignHCenter; name: "offline"; color: theme.faint; size: 48 }
                Label {
                    Layout.fillWidth: true
                    horizontalAlignment: Text.AlignHCenter
                    text: win.tr("state.offline")
                    font.pixelSize: 18
                }
                Label {
                    Layout.fillWidth: true
                    horizontalAlignment: Text.AlignHCenter
                    wrapMode: Text.Wrap
                    text: win.tr("state.offlineHelp").arg(brand.daemon)
                    color: theme.dim
                }
            }

            RowLayout {
                anchors.fill: parent
                visible: daemon.online
                spacing: 0

                // ------------------------------------------------ the list
                ScrollView {
                    id: list
                    Layout.preferredWidth: 340
                    Layout.fillHeight: true
                    contentWidth: availableWidth

                    Column {
                        width: list.availableWidth
                        bottomPadding: 12

                        SectionTitle { text: win.tr("section.problems"); visible: win.info.problems.length > 0 }
                        Repeater {
                            model: win.info.problems
                            delegate: Item {
                                id: problem
                                required property var modelData
                                width: list.availableWidth
                                implicitHeight: problemLine.implicitHeight + 14

                                Line {
                                    id: problemLine
                                    x: 16
                                    y: 7
                                    width: parent.width - 24
                                    glyph: problem.modelData.level === "error" ? "error" : "warning"
                                    glyphColor: problem.modelData.level === "error" ? theme.red : theme.yellow
                                    title: Model.problemHeading(problem.modelData, win.deviceList, win.tr)
                                    meta: Model.problemMeta(problem.modelData, win.now, win.tr, win.fmt)

                                    Repeater {
                                        model: Model.problemActions(problem.modelData)
                                        IconButton {
                                            required property var modelData
                                            glyph: Icons.ACTIONS[modelData.id] || "check"
                                            tip: win.tr(modelData.tip)
                                            onClicked: win.run(Requests.forProblem(problem.modelData, modelData.id))
                                        }
                                    }
                                }
                            }
                        }

                        SectionTitle { text: win.tr("section.offered"); visible: win.info.offered.length > 0 }
                        Repeater {
                            model: win.info.offered
                            Entry {
                                required property var modelData
                                glyph: "offered"
                                glyphColor: theme.accent
                                title: modelData.label || modelData.id
                                meta: win.tr("manager.offeredBy").arg(Model.deviceName(modelData.device, win.deviceList))
                                selected: win.view === "offered" && win.viewId === modelData.id
                                onClicked: win.choose("offered", modelData.id)
                            }
                        }

                        SectionTitle { text: win.tr("section.folders") }
                        Hint { text: win.tr("folders.none"); visible: win.folderList.length === 0 }
                        Repeater {
                            model: win.folderList
                            Entry {
                                required property var modelData
                                glyph: modelData.paused ? "pause" : modelData.type === "vault" ? "lock" : "folder"
                                title: Model.folderTitle(modelData)
                                meta: Model.folderMeta(modelData, win.tr, win.fmt)
                                selected: win.view === "folder" && win.viewId === modelData.id
                                onClicked: win.choose("folder", modelData.id)
                            }
                        }

                        SectionTitle { text: win.tr("section.devices") }
                        Hint { text: win.tr("devices.none"); visible: win.deviceList.length === 0 }
                        Repeater {
                            model: win.deviceList
                            Entry {
                                required property var modelData
                                glyph: "device"
                                glyphColor: modelData.connected ? theme.green : theme.faint
                                title: modelData.name || Model.shortId(modelData.id)
                                meta: Model.deviceMeta(modelData, win.now, win.tr, win.fmt)
                                selected: win.view === "device" && win.viewId === modelData.id
                                onClicked: win.choose("device", modelData.id)
                            }
                        }
                    }
                }

                Rectangle { Layout.fillHeight: true; implicitWidth: 1; color: theme.rule }

                // ---------------------------------------------- the detail
                ScrollView {
                    id: detail
                    Layout.fillWidth: true
                    Layout.fillHeight: true
                    contentWidth: availableWidth

                    Item {
                        width: detail.availableWidth
                        implicitHeight: pane.height + 48

                        Loader {
                            id: pane
                            x: 28
                            y: 24
                            width: parent.width - 56
                            sourceComponent: win.view === "folder" ? folderView
                                : win.view === "device" ? deviceView
                                : win.view === "offered" ? offeredView
                                : emptyView
                        }
                    }
                }
            }
        }

        // ------------------------------------- what the last action gave
        Rectangle {
            id: report
            readonly property bool failed: daemon.error !== ""
            readonly property string message: failed ? daemon.error : win.flash !== "" ? win.flash : daemon.notice

            Layout.fillWidth: true
            visible: message !== ""
            implicitHeight: reportRow.implicitHeight + 12
            color: theme.surface

            RowLayout {
                id: reportRow
                anchors.fill: parent
                anchors.leftMargin: 20
                anchors.rightMargin: 12
                spacing: 10

                Glyph { name: report.failed ? "error" : "check"; color: report.failed ? theme.red : theme.green; size: 18 }
                Label { Layout.fillWidth: true; text: report.message; wrapMode: Text.Wrap }
                IconButton {
                    opacity: report.failed ? 1 : 0
                    enabled: report.failed
                    glyph: "close"
                    tip: win.tr("action.dismiss")
                    onClicked: daemon.clearError()
                }
            }
        }
    }

    Dialog {
        id: confirm
        anchors.centerIn: parent
        width: Math.min(460, win.width - 48)
        modal: true

        contentItem: Label { id: confirmMessage; wrapMode: Text.Wrap }
        footer: DialogButtonBox {
            Button {
                text: win.tr("pair.cancel")
                flat: true
                DialogButtonBox.buttonRole: DialogButtonBox.RejectRole
            }
            Button {
                id: confirmButton
                flat: true
                Material.foreground: theme.red
                DialogButtonBox.buttonRole: DialogButtonBox.AcceptRole
            }
        }
        onAccepted: if (win.pendingAction) win.pendingAction()
        onClosed: win.pendingAction = null
    }

    // ============================================================ views

    Component {
        id: emptyView
        ColumnLayout {
            Message { text: win.tr("manager.empty") }
        }
    }

    // ---------------------------------------------------------- a folder
    Component {
        id: folderView

        ColumnLayout {
            id: fv
            readonly property var found: win.byId(win.folderList, win.viewId)
            readonly property var f: found || ({ devices: [] })
            readonly property string name: found ? Model.folderTitle(f) : ""
            readonly property bool shareable: !!found && f.type !== "vault"
            readonly property var candidates: shareable ? Model.shareCandidates(f, win.deviceList) : []
            spacing: 18

            Message { visible: !fv.found; text: win.tr("manager.gone") }

            RowLayout {
                Layout.fillWidth: true
                visible: !!fv.found
                spacing: 14

                Glyph { name: fv.f.paused ? "pause" : fv.f.type === "vault" ? "lock" : "folder"; color: theme.accent; size: 32 }
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 2
                    Label {
                        Layout.fillWidth: true
                        text: fv.name
                        font.pixelSize: 22
                        font.weight: Font.DemiBold
                        elide: Text.ElideRight
                    }
                    Label {
                        Layout.fillWidth: true
                        text: fv.found ? Model.folderMeta(fv.f, win.tr, win.fmt) : ""
                        color: theme.dim
                        wrapMode: Text.Wrap
                    }
                }
                Button {
                    visible: fv.shareable
                    flat: true
                    text: win.tr(fv.f.paused ? "action.resume" : "action.pause")
                    onClicked: win.run(Requests.setPaused(fv.f.id, !fv.f.paused))
                }
            }

            Card {
                visible: !!fv.found
                Line {
                    title: fv.f.path || ""
                    meta: fv.found ? win.tr("manager.folderInfo").arg(fv.f.id).arg(win.tr("type." + fv.f.type)) : ""
                    IconButton {
                        visible: !!fv.f.path
                        glyph: "open"
                        tip: win.tr("action.open")
                        onClicked: Qt.openUrlExternally("file://" + encodeURI(String(fv.f.path)))
                    }
                }
            }

            // A mass deletion waits for a yes.
            Card {
                visible: (fv.f.pendingDeletions || 0) > 0
                Line {
                    glyph: "warning"
                    glyphColor: theme.yellow
                    title: strings.n("manager.deletions", fv.f.pendingDeletions || 0)
                    Button {
                        flat: true
                        text: win.tr("action.confirmDeletions")
                        onClicked: win.run(Requests.confirmDeletions(fv.f.id))
                    }
                }
            }

            Card {
                visible: fv.shareable
                Heading { text: win.tr("manager.sharedWith") }
                Hint { visible: fv.f.devices.length === 0; text: win.tr("manager.sharedNone"); leftPadding: 0 }
                Repeater {
                    model: fv.shareable ? Model.folderDevices(fv.f, win.deviceList) : []
                    Line {
                        id: member
                        required property var modelData
                        readonly property var device: modelData.device
                        glyph: "device"
                        glyphColor: device && device.connected ? theme.green : theme.faint
                        title: device && device.name ? device.name : Model.shortId(modelData.id)
                        meta: device ? Model.deviceMeta(device, win.now, win.tr, win.fmt) : win.tr("manager.unknownDevice")
                        IconButton {
                            glyph: "minus"
                            tip: win.tr("manager.unshare")
                            onClicked: win.run(Requests.unshare(fv.f.id, member.modelData.id))
                        }
                    }
                }
            }

            Card {
                visible: fv.candidates.length > 0
                Heading { text: win.tr("manager.shareWith") }
                Repeater {
                    model: fv.candidates
                    Line {
                        id: candidate
                        required property var modelData
                        glyph: "device"
                        glyphColor: modelData.connected ? theme.green : theme.faint
                        title: modelData.name || Model.shortId(modelData.id)
                        meta: Model.deviceMeta(modelData, win.now, win.tr, win.fmt)
                        IconButton {
                            glyph: "add"
                            tip: win.tr("manager.share")
                            onClicked: win.run(Requests.share(fv.f.id, candidate.modelData.id))
                        }
                    }
                }
            }

            Button {
                visible: !!fv.found
                flat: true
                Material.foreground: theme.red
                text: win.tr("manager.stop")
                onClicked: {
                    var id = fv.f.id
                    win.ask(win.tr("manager.stopConfirm").arg(fv.name), win.tr("manager.stopButton"), function() {
                        win.run(Requests.removeFolder(id))
                        win.choose("", "")
                    })
                }
            }
        }
    }

    // ---------------------------------------------------------- a device
    Component {
        id: deviceView

        ColumnLayout {
            id: dv
            readonly property var found: win.byId(win.deviceList, win.viewId)
            readonly property var d: found || ({})
            readonly property string name: found ? (d.name || Model.shortId(d.id)) : ""
            readonly property var shared: found ? Model.deviceFolders(d.id, win.folderList, true) : []
            readonly property var candidates: found ? Model.deviceFolders(d.id, win.folderList, false) : []
            spacing: 18

            Message { visible: !dv.found; text: win.tr("manager.gone") }

            RowLayout {
                Layout.fillWidth: true
                visible: !!dv.found
                spacing: 14

                Glyph { name: "device"; color: dv.d.connected ? theme.green : theme.faint; size: 32 }
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 2
                    Label {
                        Layout.fillWidth: true
                        text: dv.name
                        font.pixelSize: 22
                        font.weight: Font.DemiBold
                        elide: Text.ElideRight
                    }
                    Label {
                        Layout.fillWidth: true
                        text: dv.found ? Model.deviceMeta(dv.d, win.now, win.tr, win.fmt) : ""
                        color: theme.dim
                        wrapMode: Text.Wrap
                    }
                }
            }

            Card {
                visible: !!dv.found
                Line {
                    title: win.tr("manager.deviceId")
                    meta: dv.d.id || ""
                    IconButton {
                        glyph: "copy"
                        tip: win.tr("manager.copyId")
                        onClicked: win.copy(dv.d.id)
                    }
                }
                Hint {
                    visible: !!dv.d.connected && !!dv.d.address
                    text: win.tr("manager.connectedBy").arg(dv.d.address || "")
                    leftPadding: 0
                }
                Hint {
                    visible: (dv.d.addresses || []).length > 0
                    text: win.tr("manager.addresses").arg((dv.d.addresses || []).join(", "))
                    leftPadding: 0
                }
            }

            Card {
                visible: !!dv.found
                Heading { text: win.tr("manager.deviceFolders") }
                Hint { visible: dv.shared.length === 0; text: win.tr("manager.deviceFoldersNone"); leftPadding: 0 }
                Repeater {
                    model: dv.shared
                    Line {
                        id: sharedFolder
                        required property var modelData
                        glyph: modelData.type === "vault" ? "lock" : "folder"
                        title: Model.folderTitle(modelData)
                        meta: Model.folderMeta(modelData, win.tr, win.fmt)
                        IconButton {
                            visible: sharedFolder.modelData.type !== "vault"
                            glyph: "minus"
                            tip: win.tr("manager.unshareFolder")
                            onClicked: win.run(Requests.unshare(sharedFolder.modelData.id, dv.d.id))
                        }
                    }
                }
            }

            Card {
                visible: dv.candidates.length > 0
                Heading { text: win.tr("manager.shareFolder") }
                Repeater {
                    model: dv.candidates
                    Line {
                        id: otherFolder
                        required property var modelData
                        glyph: "folder"
                        title: Model.folderTitle(modelData)
                        meta: Model.folderMeta(modelData, win.tr, win.fmt)
                        IconButton {
                            glyph: "add"
                            tip: win.tr("manager.shareFolderTip")
                            onClicked: win.run(Requests.share(otherFolder.modelData.id, dv.d.id))
                        }
                    }
                }
            }

            Hint { visible: !!dv.found; text: win.tr("manager.revokeHelp"); leftPadding: 0 }
            Button {
                visible: !!dv.found
                flat: true
                Material.foreground: theme.red
                text: win.tr("manager.revoke")
                onClicked: {
                    var id = dv.d.id
                    win.ask(win.tr("manager.revokeConfirm").arg(dv.name), win.tr("manager.revokeButton"), function() {
                        win.run(Requests.revoke(id))
                        win.choose("", "")
                    })
                }
            }
        }
    }

    // ------------------------------------------------- an offered folder
    Component {
        id: offeredView

        ColumnLayout {
            id: ov
            readonly property var found: win.byId(win.info.offered, win.viewId)
            readonly property var o: found || ({})
            readonly property string name: o.label || o.id || ""
            spacing: 18

            function accept() {
                if (offeredPath.text.trim() === "") return
                var id = ov.o.id
                win.run(Requests.accept(id, offeredPath.text))
                win.choose("folder", id)
            }

            Message { visible: !ov.found; text: win.tr("manager.gone") }

            RowLayout {
                Layout.fillWidth: true
                visible: !!ov.found
                spacing: 14

                Glyph { name: "offered"; color: theme.accent; size: 32 }
                ColumnLayout {
                    Layout.fillWidth: true
                    spacing: 2
                    Label {
                        Layout.fillWidth: true
                        text: ov.name
                        font.pixelSize: 22
                        font.weight: Font.DemiBold
                        elide: Text.ElideRight
                    }
                    Label {
                        Layout.fillWidth: true
                        text: win.tr("manager.offeredBy").arg(Model.deviceName(ov.o.device, win.deviceList))
                        color: theme.dim
                        wrapMode: Text.Wrap
                    }
                }
            }

            Card {
                visible: !!ov.found
                Label { Layout.fillWidth: true; text: win.tr("manager.offeredHelp"); wrapMode: Text.Wrap }
                TextField {
                    id: offeredPath
                    Layout.fillWidth: true
                    placeholderText: win.tr("addFolder.path")
                    text: Model.suggestedPath(ov.o.label, ov.o.id)
                    onAccepted: ov.accept()
                }
                RowLayout {
                    spacing: 8
                    Primary {
                        enabled: offeredPath.text.trim() !== ""
                        text: win.tr("action.accept")
                        onClicked: ov.accept()
                    }
                    Button {
                        flat: true
                        text: win.tr("manager.ignore")
                        onClicked: {
                            var id = ov.o.id
                            win.ask(win.tr("manager.ignoreConfirm").arg(ov.name), win.tr("manager.ignoreButton"), function() {
                                win.run(Requests.ignore(id), win.tr("offered.ignored"))
                                win.choose("", "")
                            })
                        }
                    }
                }
                Hint {
                    text: win.tr("manager.ignoreHelp").arg(brand.cli + " folder add " + (ov.o.id || ""))
                    leftPadding: 0
                }
            }
        }
    }

    // ======================================================= components
    // They only draw what they are given: nothing of the window is read from
    // inside them, so each could live in a file of its own.

    // SectionTitle: the name of a part of the list.
    component SectionTitle: Label {
        width: parent ? parent.width : 0
        leftPadding: 16
        topPadding: 18
        bottomPadding: 6
        color: theme.dim
        font.pixelSize: 12
        font.weight: Font.DemiBold
        font.capitalization: Font.AllUppercase
        font.letterSpacing: 0.6
    }

    // Heading: the name of a part of the detail.
    component Heading: Label {
        Layout.fillWidth: true
        color: theme.dim
        font.pixelSize: 13
        font.weight: Font.DemiBold
    }

    // Hint: a quiet sentence, where there is nothing to list or to explain.
    component Hint: Label {
        Layout.fillWidth: true
        width: parent ? parent.width : 0
        leftPadding: 16
        rightPadding: 16
        color: theme.dim
        wrapMode: Text.Wrap
    }

    // Message: what the detail says when it has nothing to show.
    component Message: Label {
        Layout.fillWidth: true
        topPadding: 80
        horizontalAlignment: Text.AlignHCenter
        color: theme.dim
        wrapMode: Text.Wrap
    }

    // IconButton: an action as an icon, named by its tooltip.
    component IconButton: ToolButton {
        id: iconButton
        property string glyph: ""
        property string tip: ""
        property color tint: theme.foreground

        implicitWidth: 36
        implicitHeight: 36
        padding: 0
        contentItem: Item {
            Glyph {
                anchors.centerIn: parent
                name: iconButton.glyph
                color: iconButton.enabled ? iconButton.tint : theme.faint
                size: 18
            }
        }
        Accessible.name: tip
        ToolTip.visible: tip !== "" && hovered
        ToolTip.delay: 400
        ToolTip.text: tip
    }

    // Primary: the button of what a view is for. Drawn here, flat in the
    // accent: the style's own raised button needs a shader, which a software
    // renderer does not draw.
    component Primary: Button {
        id: primary
        flat: true
        leftPadding: 18
        rightPadding: 18
        background: Rectangle {
            implicitHeight: 38
            radius: theme.radius
            color: !primary.enabled ? theme.rule : primary.down ? Qt.darker(theme.accent, 1.15) : theme.accent
        }
        contentItem: Label {
            text: primary.text
            horizontalAlignment: Text.AlignHCenter
            verticalAlignment: Text.AlignVCenter
            color: primary.enabled ? theme.accentForeground : theme.faint
            font.weight: Font.DemiBold
        }
    }

    // Entry: a row of the list, chosen with a click.
    component Entry: ItemDelegate {
        id: entry
        property string glyph: ""
        property color glyphColor: theme.foreground
        property string title: ""
        property string meta: ""
        property bool selected: false

        width: parent ? parent.width : 0
        highlighted: selected
        leftPadding: 16
        rightPadding: 16
        topPadding: 9
        bottomPadding: 9
        contentItem: RowLayout {
            spacing: 12
            Glyph { name: entry.glyph; color: entry.glyphColor; size: 20 }
            ColumnLayout {
                Layout.fillWidth: true
                spacing: 1
                Label { Layout.fillWidth: true; text: entry.title; elide: Text.ElideRight }
                Label {
                    Layout.fillWidth: true
                    visible: text !== ""
                    text: entry.meta
                    color: theme.dim
                    font.pixelSize: 12
                    elide: Text.ElideRight
                }
            }
        }
    }

    // Line: a row of the detail, with its actions at the end.
    component Line: RowLayout {
        id: line
        property string glyph: ""
        property color glyphColor: theme.foreground
        property string title: ""
        property string meta: ""
        default property alias actions: lineActions.data

        Layout.fillWidth: true
        spacing: 12

        Glyph { visible: line.glyph !== ""; name: line.glyph; color: line.glyphColor; size: 18 }
        ColumnLayout {
            Layout.fillWidth: true
            spacing: 1
            Label { Layout.fillWidth: true; visible: text !== ""; text: line.title; wrapMode: Text.Wrap }
            Label {
                Layout.fillWidth: true
                visible: text !== ""
                text: line.meta
                color: theme.dim
                font.pixelSize: 12
                wrapMode: Text.Wrap
            }
        }
        Row { id: lineActions; spacing: 2 }
    }

    // Card: things that go together in the detail.
    component Card: Rectangle {
        default property alias content: cardContent.data

        Layout.fillWidth: true
        implicitHeight: cardContent.implicitHeight + 28
        color: theme.surface
        radius: theme.radius

        ColumnLayout {
            id: cardContent
            anchors.fill: parent
            anchors.margins: 14
            spacing: 10
        }
    }
}
