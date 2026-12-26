import QtQuick
import QtQuick.Controls
import QtQuick.Controls.Material
import QtQuick.Dialogs
import QtQuick.Layouts
import "Model.js" as Model
import "Requests.js" as Requests
import "Icons.js" as Icons
import "Notices.js" as Notices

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
    // On a Mac, "mac" says when: not when the session starts the application.
    visible: !mac
    title: brand.displayName
    color: theme.background

    Material.theme: theme.dark ? Material.Dark : Material.Light
    Material.accent: theme.accent
    Material.background: theme.background
    Material.foreground: theme.foreground
    Material.roundedScale: theme.radius

    // What the right side shows: "folder", "device" or "offered" with
    // viewId, "new-folder", "pair" or "sheet"; empty when nothing is chosen.
    // The command line can open one (--view).
    property string view: startView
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

    // say shows a word from the window itself, for a moment.
    function say(text) {
        flash = text
        flashTimer.restart()
    }

    function copy(text) {
        clipboard.text = String(text)
        clipboard.selectAll()
        clipboard.copy()
        say(tr("pair.copied"))
    }

    // What the menu bar of a Mac shows, and the notifications: there the
    // daemon has no way of its own to send them.
    property var told: ({})

    function notifyProblems() {
        if (!mac || !daemon.online) return
        var checked = Notices.check(told, info.problems, Date.now())
        told = checked.memory
        if (checked.waiting) noticeTimer.restart()
        // Someone looking at the window sees them there.
        if (win.visible && win.active) return
        if (checked.fresh.length > 3) {
            mac.notify(brand.displayName, strings.n("state.problem", checked.fresh.length))
            return
        }
        checked.fresh.forEach(function (p) {
            mac.notify(Model.problemHeading(p, win.deviceList, win.tr), Model.problemMeta(p, Date.now(), win.tr, win.fmt))
        })
    }

    onVisibleChanged: if (mac) mac.windowShown(visible)
    Timer { id: noticeTimer; interval: Notices.LASTS; onTriggered: win.notifyProblems() }
    Connections {
        target: mac
        function onOpenRequested() {
            win.show()
            win.raise()
            win.requestActivate()
        }
        function onFailed(error) { daemon.report(error) }
        // The system has just started the daemon.
        function onBackgroundChanged() { daemon.refresh() }
    }
    Connections {
        target: mac ? daemon : null
        function onChanged() {
            mac.showState(win.syncState, win.stateText)
            if (daemon.online) mac.updated(win.info.version || "")
            win.notifyProblems()
        }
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
            Button {
                visible: daemon.online
                flat: true
                text: win.tr("manager.newFolder")
                onClicked: win.choose("new-folder", "")
            }
            Button {
                visible: daemon.online
                flat: true
                text: win.tr("manager.addDevice")
                onClicked: win.choose("pair", "")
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
                readonly property bool ours: !!mac && mac.background !== "none" && mac.background !== "manual"

                Glyph { Layout.alignment: Qt.AlignHCenter; name: "offline"; color: theme.faint; size: 48 }
                Label {
                    Layout.fillWidth: true
                    horizontalAlignment: Text.AlignHCenter
                    text: win.tr("state.offline")
                    font.pixelSize: 18
                }
                // systemd starts it on Linux. On a Mac the application does,
                // unless the person installed the launchd agent.
                Label {
                    objectName: "offlineHelp"
                    Layout.fillWidth: true
                    horizontalAlignment: Text.AlignHCenter
                    wrapMode: Text.Wrap
                    text: parent.ours ? win.tr("mac." + mac.background).arg(mac.background === "on" ? brand.daemon : brand.displayName)
                        : win.tr(Qt.platform.os === "osx" ? "desktop.offlineHelpMac" : "state.offlineHelp").arg(brand.daemon)
                    color: theme.dim
                }
                Primary {
                    objectName: "startDaemon"
                    Layout.alignment: Qt.AlignHCenter
                    visible: parent.ours && (mac.background === "off" || mac.background === "approval")
                    text: win.tr(parent.ours && mac.background === "approval" ? "mac.settings" : "mac.enable")
                    onClicked: mac.background === "approval" ? mac.openSettings() : mac.enable()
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
                                            // An action with a view of its own opens it
                                            // (the recovery sheet); the others are requests.
                                            onClicked: modelData.view ? win.choose(modelData.view, "")
                                                : win.run(Requests.forProblem(problem.modelData, modelData.id))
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
                                : win.view === "new-folder" ? newFolderView
                                : win.view === "pair" ? pairView
                                : win.view === "sheet" ? sheetView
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

            Destructive {
                visible: !!fv.found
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
            Destructive {
                visible: !!dv.found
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

    // -------------------------------------------------------- new folder
    Component {
        id: newFolderView

        ColumnLayout {
            id: nf
            property string type: "sendreceive"
            property var chosen: []
            readonly property string defaultName: Model.labelFromPath(pathField.text)
            spacing: 18

            function toggle(id) {
                chosen = chosen.indexOf(id) < 0 ? chosen.concat([id]) : chosen.filter(function(other) { return other !== id })
            }

            function create() {
                var path = pathField.text.trim()
                if (path === "") return
                var label = nameField.text.trim() || defaultName || path
                var id = Model.newFolderId(label, Model.randomTail())
                win.run(Requests.createFolder(id, path, label, type, chosen))
                win.choose("folder", id)
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 14
                Glyph { name: "folder"; color: theme.accent; size: 32 }
                Label {
                    Layout.fillWidth: true
                    text: win.tr("manager.newFolder")
                    font.pixelSize: 22
                    font.weight: Font.DemiBold
                }
            }
            Hint { text: win.tr("manager.newFolderHelp"); leftPadding: 0 }

            Card {
                RowLayout {
                    Layout.fillWidth: true
                    spacing: 8
                    TextField {
                        id: pathField
                        Layout.fillWidth: true
                        placeholderText: win.tr("manager.path")
                        onAccepted: nf.create()
                    }
                    Button {
                        flat: true
                        text: win.tr("desktop.browse")
                        onClicked: folderDialog.open()
                    }
                }
                TextField {
                    id: nameField
                    Layout.fillWidth: true
                    placeholderText: nf.defaultName !== ""
                        ? win.tr("manager.nameDefault").arg(nf.defaultName) : win.tr("manager.name")
                    onAccepted: nf.create()
                }
            }

            Card {
                Heading { text: win.tr("manager.type") }
                Repeater {
                    model: Model.FOLDER_TYPES
                    RadioButton {
                        required property string modelData
                        text: win.tr("type." + modelData)
                        checked: nf.type === modelData
                        onClicked: nf.type = modelData
                    }
                }
                Hint { text: win.tr("manager.typeHelp." + nf.type); leftPadding: 0 }
            }

            Card {
                Heading { text: win.tr("manager.devices") }
                Hint { visible: win.deviceList.length === 0; text: win.tr("manager.noDevice"); leftPadding: 0 }
                Repeater {
                    model: win.deviceList
                    CheckBox {
                        required property var modelData
                        text: (modelData.name || Model.shortId(modelData.id)) + " · "
                            + win.tr(modelData.trust === "untrusted" ? "device.untrusted" : "device.trusted")
                        checked: nf.chosen.indexOf(modelData.id) >= 0
                        onClicked: nf.toggle(modelData.id)
                    }
                }
            }

            Primary {
                enabled: pathField.text.trim() !== ""
                text: win.tr("manager.create")
                onClicked: nf.create()
            }

            FolderDialog {
                id: folderDialog
                onAccepted: pathField.text = decodeURIComponent(String(selectedFolder).replace(/^file:\/\//, ""))
            }
        }
    }

    // ---------------------------------------------------- recovery sheet
    // Created on request, shown to be printed, and forgotten with the view:
    // the daemon does not keep its secret either (SPEC.md section 14).
    Component {
        id: sheetView

        ColumnLayout {
            id: sv
            objectName: "sheetView"
            property var sheet: null
            property int pending: -1
            readonly property string layout: sv.sheet ? Model.sheetLayout(sv.sheet.text) : ""
            readonly property var lines: sv.sheet ? [
                win.tr("sheet.created").arg(new Date(sv.sheet.created).toLocaleString(Qt.locale(), Locale.ShortFormat)),
                win.tr("sheet.folders").arg((sv.sheet.folders || []).join(", ")),
                win.tr("sheet.nodes").arg((sv.sheet.nodes || []).join(", "))
            ] : []
            spacing: 18

            function create() {
                sv.pending = daemon.call("POST", "/recovery-sheet", null)
            }

            function printSheet() {
                var page = sv.lines.concat(["", win.tr("sheet.restore").arg(brand.cli), win.tr("sheet.warning")])
                if (printer.printSheet(win.tr("sheet.title"), page, sv.layout, sv.sheet.qr ? sv.sheet.qr.rows : []))
                    win.say(win.tr("sheet.printed"))
            }

            Connections {
                target: daemon

                function onReplied(id, ok, reply, error) {
                    if (id !== sv.pending) return
                    sv.pending = -1
                    if (ok && reply && reply.text) sv.sheet = reply
                    else daemon.report(error)
                }
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 14
                Glyph { name: "lock"; color: theme.accent; size: 32 }
                Label {
                    Layout.fillWidth: true
                    text: win.tr("sheet.title")
                    font.pixelSize: 22
                    font.weight: Font.DemiBold
                }
            }

            Card {
                Label { Layout.fillWidth: true; text: win.tr("sheet.text"); wrapMode: Text.Wrap }
                Label { Layout.fillWidth: true; text: win.tr("sheet.warning"); color: theme.yellow; wrapMode: Text.Wrap }
                Primary {
                    visible: !sv.sheet
                    enabled: sv.pending < 0
                    text: win.tr("sheet.create")
                    onClicked: sv.create()
                }
            }

            Card {
                visible: !!sv.sheet
                Label {
                    Layout.fillWidth: true
                    text: sv.lines.join("\n")
                    color: theme.dim
                    wrapMode: Text.Wrap
                }
                TextEdit {
                    objectName: "sheetText"
                    Layout.fillWidth: true
                    readOnly: true
                    selectByMouse: true
                    text: sv.layout
                    color: theme.foreground
                    selectionColor: theme.accent
                    selectedTextColor: theme.accentForeground
                    font.family: fixedFont.family
                    font.pixelSize: 14
                    wrapMode: TextEdit.WrapAnywhere
                }
                QrCode {
                    Layout.alignment: Qt.AlignHCenter
                    visible: !!(sv.sheet && sv.sheet.qr)
                    offer: sv.sheet && sv.sheet.qr ? sv.sheet.qr : null
                    side: 300
                }
                Label {
                    Layout.fillWidth: true
                    text: win.tr("sheet.restore").arg(brand.cli)
                    color: theme.dim
                    wrapMode: Text.Wrap
                }
                RowLayout {
                    spacing: 8
                    Primary {
                        text: win.tr("sheet.print")
                        onClicked: sv.printSheet()
                    }
                    Button {
                        flat: true
                        text: win.tr("sheet.hide")
                        onClicked: sv.sheet = null
                    }
                }
            }
        }
    }

    // ----------------------------------------------------------- pairing
    Component {
        id: pairView

        ColumnLayout {
            id: pv
            objectName: "pairView"
            property bool untrusted: false
            property var granted: []
            // The code being shown, and the call that asked for it.
            property var offer: null
            property int pending: -1
            property double offerTime: 0
            property double tick: Date.now()
            property string joinError: ""
            property string useError: ""
            readonly property int remaining: offer ? Model.remainingSeconds(offer.expires, tick) : 0
            readonly property var grantable: win.folderList.filter(function(f) { return f.type !== "vault" })
            spacing: 18

            function toggle(id) {
                granted = granted.indexOf(id) < 0 ? granted.concat([id]) : granted.filter(function(other) { return other !== id })
            }

            // show asks the daemon for a code, with the trust and the folders
            // chosen above.
            function show() {
                offer = null
                var request = Requests.pairing(untrusted, granted)
                pending = daemon.call(request.method, request.path, request.body)
            }

            function cancel() {
                if (offer) win.run(Requests.cancelPairing())
                offer = null
            }

            function adopt() {
                if (!Requests.isJoinString(joinField.text)) {
                    joinError = win.tr("manager.badJoin")
                    return
                }
                joinError = ""
                win.run(Requests.adopt(joinField.text, untrusted, granted))
                joinField.text = ""
            }

            function use() {
                if (!Requests.isPairString(useField.text)) {
                    useError = win.tr("desktop.badPair")
                    return
                }
                useError = ""
                win.run(Requests.use(useField.text))
                useField.text = ""
            }

            // A code left on the screen is of no use once the view is gone.
            Component.onDestruction: if (offer) daemon.run("DELETE", "/pairing", null, "")

            Timer { interval: 1000; repeat: true; running: !!pv.offer; onTriggered: pv.tick = Date.now() }

            Connections {
                target: daemon

                function onReplied(id, ok, reply, error) {
                    if (id !== pv.pending) return
                    pv.pending = -1
                    var parsed = ok ? Model.parseOffer(JSON.stringify(reply)) : null
                    if (parsed && parsed.ok) {
                        pv.offerTime = Date.now() - 1000
                        pv.tick = Date.now()
                        pv.offer = parsed
                    } else {
                        daemon.report(error)
                    }
                }

                // The device that scanned the code is in: the code is spent.
                function onPublished(event) {
                    if (event.type === "device-paired" && pv.offer && Date.parse(event.time) >= pv.offerTime) {
                        pv.offer = null
                        win.say(win.tr("pair.done").arg(event.name || ""))
                    }
                }
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 14
                Glyph { name: "devices"; color: theme.accent; size: 32 }
                Label {
                    Layout.fillWidth: true
                    text: win.tr("manager.addDevice")
                    font.pixelSize: 22
                    font.weight: Font.DemiBold
                }
            }

            Card {
                visible: !pv.offer
                Heading { text: win.tr("manager.trust") }
                RadioButton {
                    text: win.tr("manager.trusted")
                    checked: !pv.untrusted
                    onClicked: pv.untrusted = false
                }
                RadioButton {
                    text: win.tr("manager.untrusted")
                    checked: pv.untrusted
                    onClicked: pv.untrusted = true
                }
                Hint { text: win.tr(pv.untrusted ? "manager.untrustedHelp" : "manager.trustedHelp"); leftPadding: 0 }
            }

            Card {
                visible: !pv.offer && pv.grantable.length > 0
                Heading { text: win.tr("manager.grant") }
                Repeater {
                    model: pv.grantable
                    CheckBox {
                        required property var modelData
                        text: Model.folderTitle(modelData)
                        checked: pv.granted.indexOf(modelData.id) >= 0
                        onClicked: pv.toggle(modelData.id)
                    }
                }
            }

            Primary {
                visible: !pv.offer
                enabled: pv.pending < 0
                text: win.tr("manager.showCode")
                onClicked: pv.show()
            }

            // The code: to scan, or to paste on the other device.
            Card {
                visible: !!pv.offer
                Label { Layout.fillWidth: true; text: win.tr("pair.scan"); wrapMode: Text.Wrap }
                QrCode { Layout.alignment: Qt.AlignHCenter; offer: pv.offer; faded: pv.remaining === 0 }
                Label {
                    Layout.fillWidth: true
                    horizontalAlignment: Text.AlignHCenter
                    text: pv.remaining > 0 ? win.tr("pair.expires").arg(Model.formatCountdown(pv.remaining)) : win.tr("pair.expired")
                    color: pv.remaining > 0 ? theme.dim : theme.yellow
                }
                Label {
                    Layout.fillWidth: true
                    text: pv.offer ? pv.offer.payload : ""
                    color: theme.dim
                    font.pixelSize: 12
                    wrapMode: Text.WrapAnywhere
                }
                RowLayout {
                    spacing: 8
                    Button {
                        flat: true
                        text: win.tr("pair.copy")
                        onClicked: win.copy(pv.offer.payload)
                    }
                    Button {
                        flat: true
                        text: win.tr("desktop.newCode")
                        onClicked: pv.show()
                    }
                    Button {
                        flat: true
                        text: win.tr("pair.cancel")
                        onClicked: pv.cancel()
                    }
                }
            }

            // A device without a screen shows a string instead of scanning.
            Card {
                visible: !pv.offer
                Heading { text: win.tr("manager.headless") }
                Hint { text: win.tr("manager.headlessHelp").arg(brand.cli); leftPadding: 0 }
                TextField {
                    id: joinField
                    Layout.fillWidth: true
                    placeholderText: win.tr("manager.joinPlaceholder")
                    onAccepted: pv.adopt()
                }
                Hint { visible: pv.joinError !== ""; text: pv.joinError; color: theme.red; leftPadding: 0 }
                Button {
                    flat: true
                    enabled: joinField.text.trim() !== ""
                    text: win.tr("manager.adopt")
                    onClicked: pv.adopt()
                }
            }

            // The other way round: this computer joins the group of a device
            // that shows a code.
            Card {
                visible: !pv.offer
                Heading { text: win.tr("desktop.use") }
                Hint { text: win.tr("desktop.useHelp"); leftPadding: 0 }
                TextField {
                    id: useField
                    Layout.fillWidth: true
                    placeholderText: win.tr("desktop.usePlaceholder")
                    onAccepted: pv.use()
                }
                Hint { visible: pv.useError !== ""; text: pv.useError; color: theme.red; leftPadding: 0 }
                Button {
                    flat: true
                    enabled: useField.text.trim() !== ""
                    text: win.tr("desktop.useButton")
                    onClicked: pv.use()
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

    // Destructive: the button of what stops or removes something, drawn as
    // macOS draws its own: a compact raised plate, its label in red.
    component Destructive: Button {
        id: destructive
        flat: true
        topInset: 0
        bottomInset: 0
        leftPadding: 14
        rightPadding: 14
        topPadding: 5
        bottomPadding: 5
        implicitHeight: 30
        background: Rectangle {
            radius: 6
            color: destructive.down ? Qt.tint(theme.rule, Qt.alpha(theme.foreground, 0.18))
                : destructive.hovered ? Qt.tint(theme.rule, Qt.alpha(theme.foreground, 0.08)) : theme.rule
            border.width: destructive.visualFocus ? 2 : 1
            border.color: destructive.visualFocus ? theme.accent : Qt.alpha(theme.foreground, 0.16)
        }
        contentItem: Label {
            text: destructive.text
            horizontalAlignment: Text.AlignHCenter
            verticalAlignment: Text.AlignVCenter
            color: theme.red
            font.pixelSize: 13
            font.weight: Font.Medium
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
