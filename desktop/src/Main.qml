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
    // A recovery sheet is on the screen or on its way, and was not printed.
    // For the daemon it is made: once it is gone, nothing says that there is
    // none.
    property bool sheetAtRisk: false
    // A word about something the window did itself ("Copié").
    property string flash: ""
    // An action is on its way, or was a moment ago: what is asked with a
    // double click is asked once, even when the list has moved under the
    // pointer between the two.
    readonly property bool busy: daemon.busy || doubleClick.running
    // It takes long enough to be said.
    property bool slow: false
    // Relative times ("vu il y a 3 min") are drawn against this.
    property double now: Date.now()

    readonly property var overview: Model.parseOverview(JSON.stringify(daemon.overview)).overview
    readonly property var info: overview.status
    readonly property var folderList: overview.folders
    readonly property var deviceList: overview.devices
    readonly property string syncState: Model.barState(overview, daemon.online, daemon.silent)
    readonly property string stateText: syncState === "problem"
        ? strings.n("state.problem", Model.problemCount(overview)) : strings.t("state." + syncState)
    readonly property color stateColor: syncState === "ok" ? theme.green
        : syncState === "syncing" ? theme.accent
        : syncState === "offline" || syncState === "silent" ? theme.dim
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

    // choose shows a folder, a device or an offered folder; the view is made
    // anew each time, so that nothing typed for one stays for the next. The
    // one on show stays as it is, with what is typed in it.
    function choose(kind, id) {
        if (kind === view && id === viewId) return
        if (sheetAtRisk) return leaveSheet(function() { choose(kind, id) })
        view = ""
        viewId = id
        view = kind
    }

    // run sends one of Requests.js's requests, with the words for its outcome
    // (Daemon.announce): name at least.
    function run(request, words) {
        if (request) daemon.run(request.method, request.path, request.body, Object.assign({ done: tr("done") }, words))
    }

    // act does what a problem offers: opens the view made for it (the
    // recovery sheet), asks before it deletes, or sends the request.
    function act(problem, action) {
        if (action.view) choose(action.view, "")
        else if (action.id === "confirm") confirmDeletions(problem.folder)
        else if (action.id === "giveUp") giveUp(problem)
        else run(Requests.forProblem(problem, action.id),
            { name: Model.named(tr(action.tip), Model.problemWhere(problem, deviceList)) })
    }

    // confirmDeletions asks with the number of files, which the daemon then
    // holds to: it refuses when more of them wait by the time of the answer.
    function confirmDeletions(folderId) {
        var folder = Model.byId(folderList, folderId)
        var count = folder ? folder.pendingDeletions || 0 : 0
        // Done in the meantime: there is nothing left to ask.
        if (count === 0) return daemon.refresh()
        // Version 0.14.4 does not read the number, and applies all that waits.
        if (!(info.api >= 1)) return daemon.report(tr("desktop.oldDaemon"))
        var name = Model.folderTitle(folder)
        ask(strings.n("manager.deletionsConfirm", count).arg(name), tr("manager.deletionsButton"), function() {
            run(Requests.confirmDeletions(folderId, count), { name: Model.named(tr("action.confirmDeletions"), name) })
        })
    }

    // giveUp asks before a restoration waits no more for the node that a
    // problem names: the files that it alone keeps are lost to it.
    function giveUp(problem) {
        var name = Model.deviceName(problem.device, deviceList)
        var button = tr("action.giveUpNode")
        ask(tr("manager.giveUpConfirm").arg(name), button, function() {
            run(Requests.giveUp(problem), { name: Model.named(button, name), done: tr("manager.givenUp").arg(name) })
        })
    }

    // ask shows the confirmation dialog for an action that is hard to undo.
    function ask(message, confirmText, action) {
        confirmMessage.text = message
        confirmButton.text = confirmText
        pendingAction = action
        confirm.open()
    }

    // leaveSheet asks before a sheet that was not printed goes away.
    function leaveSheet(then) {
        ask(tr("sheet.leaveConfirm"), tr("sheet.leaveButton"), function() {
            sheetAtRisk = false
            then()
        })
    }

    onClosing: function(close) {
        if (!sheetAtRisk) return
        close.accepted = false
        leaveSheet(function() { win.close() })
    }

    // say shows a word from the window itself, for a moment. It does not hide
    // what failed.
    function say(text) {
        flash = text
        flashTimer.restart()
    }

    function copy(text) {
        daemon.clearError()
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
        if (checked.notices.length > 3) {
            mac.notify(brand.displayName, strings.n("state.problem", checked.notices.reduce(function (sum, n) { return sum + n.count }, 0)))
            return
        }
        checked.notices.forEach(function (n) {
            var p = n.problems[0]
            if (n.problems.length === 1) {
                mac.notify(Model.problemHeading(p, win.deviceList, win.tr, win.fmt), Model.problemMeta(p, Date.now(), win.tr, win.fmt))
                return
            }
            var title = Model.problemTitle(p, win.tr)
            if (p.source) title = (p.sourceName || Model.shortId(p.source)) + " · " + title
            var lines = n.problems.slice(0, 3).map(function (q) { return Model.problemWhere(q, win.deviceList) || q.message || "" })
            mac.notify(title, [strings.n("state.problem", n.count)].concat(lines).join("\n"))
        })
    }

    onVisibleChanged: {
        if (!mac) return
        mac.windowShown(visible)
        // The application goes on without its window, but not what is secret
        // in it: the pairing code stops working, the recovery sheet is gone.
        if (!visible && (view === "pair" || view === "sheet")) choose("", "")
    }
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
    Timer { id: doubleClick; interval: Qt.styleHints.mouseDoubleClickInterval }
    Timer { interval: 600; running: daemon.busy; onTriggered: win.slow = true }
    Connections {
        target: daemon
        function onBusyChanged() {
            if (daemon.busy) {
                doubleClick.restart()
                win.flash = ""
            } else {
                win.slow = false
            }
        }
        // What went well before is not what is said last.
        function onErrorChanged() { if (daemon.error !== "") win.flash = "" }
    }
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
                Plain {
                    Layout.fillWidth: true
                    text: daemon.loaded ? win.stateText : ""
                    font.pixelSize: 20
                    font.weight: Font.DemiBold
                    elide: Text.ElideRight
                }
                Plain {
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

            // The daemon is stopped, or stuck: say so, and how to start it.
            ColumnLayout {
                anchors.centerIn: parent
                width: Math.min(parent.width - 80, 520)
                visible: daemon.loaded && !daemon.online
                spacing: 10
                readonly property bool ours: !!mac && mac.background !== "none" && mac.background !== "manual"

                Glyph { Layout.alignment: Qt.AlignHCenter; name: "offline"; color: theme.faint; size: 48 }
                Plain {
                    Layout.fillWidth: true
                    horizontalAlignment: Text.AlignHCenter
                    text: win.stateText
                    font.pixelSize: 18
                }
                // systemd starts it on Linux. On a Mac the application does,
                // unless the person installed the launchd agent.
                readonly property string help: daemon.silent ? "silentHelp" : "offlineHelp"
                Plain {
                    objectName: "offlineHelp"
                    Layout.fillWidth: true
                    horizontalAlignment: Text.AlignHCenter
                    wrapMode: Text.Wrap
                    // A daemon that is stuck runs: it is to restart, under
                    // the name of the agent that started it.
                    text: parent.ours && !daemon.silent
                        ? win.tr("mac." + mac.background).arg(mac.background === "on" ? brand.daemon : brand.displayName)
                        : win.tr(Qt.platform.os === "osx" ? "desktop." + parent.help + "Mac" : "state." + parent.help)
                            .arg(parent.ours && mac.background === "on" ? brand.name + ".daemon" : brand.daemon)
                    color: theme.dim
                }
                Primary {
                    objectName: "startDaemon"
                    Layout.alignment: Qt.AlignHCenter
                    visible: parent.ours && !daemon.silent && (mac.background === "off" || mac.background === "approval")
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
                            model: Model.shownProblems(win.info.problems)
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
                                    title: Model.problemHeading(problem.modelData, win.deviceList, win.tr, win.fmt)
                                    meta: Model.problemMeta(problem.modelData, win.now, win.tr, win.fmt)

                                    Repeater {
                                        model: Model.problemActions(problem.modelData)
                                        IconButton {
                                            required property var modelData
                                            enabled: !win.busy
                                            glyph: Icons.ACTIONS[modelData.id] || "check"
                                            tip: win.tr(modelData.tip)
                                            onClicked: win.act(problem.modelData, modelData)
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
                                title: Model.deviceTitle(modelData)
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
            readonly property string done: win.flash !== "" ? win.flash : daemon.notice
            readonly property bool waiting: !failed && done === "" && win.slow
            readonly property string message: failed ? Model.clean(daemon.error) : waiting ? win.tr("busy") : done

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

                Glyph {
                    name: report.failed ? "error" : report.waiting ? "sync" : "check"
                    color: report.failed ? theme.red : report.waiting ? theme.accent : theme.green
                    size: 18
                }
                Plain { Layout.fillWidth: true; text: report.message; wrapMode: Text.Wrap }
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

        contentItem: Plain { id: confirmMessage; wrapMode: Text.Wrap }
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
        // Taken out before it is done: a second click, while the dialog goes
        // away, has nothing left to do.
        onAccepted: {
            var action = win.pendingAction
            win.pendingAction = null
            if (action) action()
        }
        onRejected: win.pendingAction = null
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
            readonly property var found: Model.byId(win.folderList, win.viewId)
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
                    Plain {
                        Layout.fillWidth: true
                        text: fv.name
                        font.pixelSize: 22
                        font.weight: Font.DemiBold
                        elide: Text.ElideRight
                    }
                    Plain {
                        Layout.fillWidth: true
                        text: fv.found ? Model.folderMeta(fv.f, win.tr, win.fmt) : ""
                        color: theme.dim
                        wrapMode: Text.Wrap
                    }
                }
                Button {
                    visible: fv.shareable
                    flat: true
                    enabled: !win.busy
                    text: win.tr(fv.f.paused ? "action.resume" : "action.pause")
                    onClicked: win.run(Requests.setPaused(fv.f.id, !fv.f.paused), { name: Model.named(text, fv.name) })
                }
            }

            Card {
                visible: !!fv.found
                Line {
                    title: Model.clean(fv.f.path)
                    meta: fv.found ? win.tr("manager.folderInfo").arg(fv.f.id).arg(win.tr("type." + fv.f.type)) : ""
                    IconButton {
                        visible: !!fv.f.path
                        glyph: "open"
                        tip: win.tr("action.open")
                        onClicked: Qt.openUrlExternally(Model.fileUrl(fv.f.path))
                    }
                }
                Hint { visible: (fv.f.receiveOnlyChanges || 0) > 0; text: win.tr("manager.typeHelp.receiveonly"); leftPadding: 0 }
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
                        enabled: !win.busy
                        text: win.tr("action.confirmDeletions")
                        onClicked: win.confirmDeletions(fv.f.id)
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
                        title: device ? Model.deviceTitle(device) : Model.shortId(modelData.id)
                        meta: device ? Model.deviceMeta(device, win.now, win.tr, win.fmt) : win.tr("manager.unknownDevice")
                        IconButton {
                            enabled: !win.busy
                            glyph: "minus"
                            tip: win.tr("manager.unshare")
                            onClicked: win.run(Requests.unshare(fv.f.id, member.modelData.id),
                                { name: Model.named(tip, fv.name, member.title) })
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
                        title: Model.deviceTitle(modelData)
                        meta: Model.deviceMeta(modelData, win.now, win.tr, win.fmt)
                        IconButton {
                            enabled: !win.busy
                            glyph: "add"
                            tip: win.tr("manager.share")
                            onClicked: win.run(Requests.share(fv.f.id, candidate.modelData.id),
                                { name: Model.named(tip, fv.name, candidate.title) })
                        }
                    }
                }
            }

            Destructive {
                visible: !!fv.found
                text: win.tr("manager.stop")
                onClicked: {
                    var id = fv.f.id
                    var words = { name: Model.named(text, fv.name), undone: win.tr("manager.stopUndone").arg(fv.name) }
                    win.ask(win.tr("manager.stopConfirm").arg(fv.name), win.tr("manager.stopButton"), function() {
                        win.run(Requests.removeFolder(id), words)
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
            readonly property var found: Model.byId(win.deviceList, win.viewId)
            readonly property var d: found || ({})
            readonly property string name: found ? Model.deviceTitle(d) : ""
            readonly property var shared: found ? Model.deviceFolders(d.id, win.folderList, true) : []
            readonly property var candidates: found ? Model.deviceFolders(d.id, win.folderList, false) : []
            readonly property string hereOnly: Model.hereOnly(win.info, win.viewId, win.tr)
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
                    Plain {
                        Layout.fillWidth: true
                        text: dv.name
                        font.pixelSize: 22
                        font.weight: Font.DemiBold
                        elide: Text.ElideRight
                    }
                    Plain {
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
                            enabled: !win.busy
                            glyph: "minus"
                            tip: win.tr("manager.unshareFolder")
                            onClicked: win.run(Requests.unshare(sharedFolder.modelData.id, dv.d.id),
                                { name: Model.named(tip, sharedFolder.title, dv.name) })
                        }
                    }
                }
            }

            // The warning that there is no sheet goes once one is made: this
            // leads to another.
            Card {
                visible: dv.d.trust === "untrusted" && dv.shared.length > 0
                Heading { text: win.tr("sheet.title") }
                Hint { text: win.tr("sheet.text"); leftPadding: 0 }
                Button {
                    flat: true
                    text: win.tr("action.recoverySheet")
                    onClicked: win.choose("sheet", "")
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
                            enabled: !win.busy
                            glyph: "add"
                            tip: win.tr("manager.shareFolderTip")
                            onClicked: win.run(Requests.share(otherFolder.modelData.id, dv.d.id),
                                { name: Model.named(tip, otherFolder.title, dv.name) })
                        }
                    }
                }
            }

            Hint { visible: !!dv.found; text: dv.hereOnly || win.tr("manager.revokeHelp"); leftPadding: 0 }
            Destructive {
                visible: !!dv.found
                text: win.tr(dv.hereOnly ? "manager.revokeHere" : "manager.revoke")
                onClicked: {
                    var id = dv.d.id
                    var words = { name: Model.named(text, dv.name), undone: win.tr("manager.revokeUndone").arg(dv.name) }
                    var question = win.tr(dv.hereOnly ? "manager.revokeHereConfirm" : "manager.revokeConfirm")
                    win.ask(Model.fill(question, dv.name, dv.hereOnly), win.tr("manager.revokeButton"), function() {
                        win.run(Requests.revoke(id), words)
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
            readonly property var found: Model.byId(win.info.offered, win.viewId)
            readonly property var o: found || ({})
            readonly property string name: o.label || o.id || ""
            spacing: 18

            function accept() {
                if (win.busy || offeredPath.text.trim() === "") return
                offeredForm.send(Requests.accept(ov.o.id, offeredPath.text))
            }

            // The place to suggest is given once: what is typed over it is
            // the person's, whatever the daemon says in the meantime.
            Component.onCompleted: offeredPath.text = Model.suggestedPath(ov.o.label, ov.o.id)

            Submission {
                id: offeredForm
                name: Model.named(win.tr("action.accept"), ov.name)
                onAccepted: win.choose("folder", win.viewId)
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
                    Plain {
                        Layout.fillWidth: true
                        text: ov.name
                        font.pixelSize: 22
                        font.weight: Font.DemiBold
                        elide: Text.ElideRight
                    }
                    Plain {
                        Layout.fillWidth: true
                        text: win.tr("manager.offeredBy").arg(Model.deviceName(ov.o.device, win.deviceList))
                        color: theme.dim
                        wrapMode: Text.Wrap
                    }
                }
            }

            Card {
                visible: !!ov.found
                Plain { Layout.fillWidth: true; text: win.tr("manager.offeredHelp"); wrapMode: Text.Wrap }
                TextField {
                    id: offeredPath
                    Layout.fillWidth: true
                    placeholderText: win.tr("addFolder.path")
                    onAccepted: ov.accept()
                }
                Refusal { form: offeredForm }
                RowLayout {
                    spacing: 8
                    Primary {
                        enabled: !win.busy && offeredPath.text.trim() !== ""
                        text: win.tr("action.accept")
                        onClicked: ov.accept()
                    }
                    Button {
                        flat: true
                        enabled: !win.busy
                        text: win.tr("manager.ignore")
                        onClicked: {
                            var id = ov.o.id
                            var words = {
                                name: Model.named(text, ov.name),
                                undone: win.tr("manager.ignoreUndone").arg(ov.name),
                                done: win.tr("offered.ignored")
                            }
                            win.ask(win.tr("manager.ignoreConfirm").arg(ov.name), win.tr("manager.ignoreButton"), function() {
                                win.run(Requests.ignore(id), words)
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
            property string newId: ""
            readonly property string defaultName: Model.labelFromPath(pathField.text)
            spacing: 18

            function toggle(id) {
                chosen = chosen.indexOf(id) < 0 ? chosen.concat([id]) : chosen.filter(function(other) { return other !== id })
            }

            function create() {
                var path = pathField.text.trim()
                if (win.busy || path === "") return
                var label = nameField.text.trim() || defaultName || path
                newId = Model.newFolderId(label, Model.randomTail())
                newForm.send(Requests.createFolder(newId, path, label, type, chosen))
            }

            Submission {
                id: newForm
                name: Model.named(win.tr("manager.create"), pathField.text)
                onAccepted: win.choose("folder", nf.newId)
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 14
                Glyph { name: "folder"; color: theme.accent; size: 32 }
                Plain {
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
                        ? win.tr("manager.nameDefault").arg(Model.unmarked(nf.defaultName)) : win.tr("manager.name")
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
                    Check {
                        required property var modelData
                        text: Model.deviceTitle(modelData) + " · "
                            + win.tr(modelData.trust === "untrusted" ? "device.untrusted" : "device.trusted")
                        checked: nf.chosen.indexOf(modelData.id) >= 0
                        onClicked: nf.toggle(modelData.id)
                    }
                }
            }

            Refusal { form: newForm }
            Primary {
                enabled: !win.busy && pathField.text.trim() !== ""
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
            readonly property string layout: sv.sheet ? Model.sheetLayout(sv.sheet.text) : ""
            readonly property string created: sv.sheet ? new Date(sv.sheet.created).toLocaleString(Qt.locale(), Locale.ShortFormat) : ""
            readonly property var lines: sv.sheet ? [
                win.tr("sheet.created").arg(sv.created),
                win.tr("sheet.folders").arg(sv.names(sv.sheet.folders)),
                win.tr("sheet.nodes").arg(sv.names(sv.sheet.nodes))
            ].concat(sv.sheet.qr ? [] : [win.tr("sheet.noQr")]) : []
            spacing: 18

            function names(list) {
                return (list || []).map(function(name) { return Model.clean(name) }).join(", ")
            }

            function create() {
                sheetForm.send(Requests.recoverySheet())
            }

            // A sheet of which a page is missing restores nothing: what came
            // out is said, and how many pages that is. The foot of a page ends
            // with a character that no sheet has: some viewers copy several
            // pages without a break between two of them.
            function printSheet() {
                var above = sv.lines.concat(["", win.tr("sheet.restore").arg(brand.cli), win.tr("sheet.warning")])
                var pages = printer.printSheet(win.tr("sheet.title"), above, sv.layout, sv.sheet.qr ? sv.sheet.qr.rows : [],
                    win.tr("sheet.page").arg(sv.created))
                if (pages > 0) {
                    win.sheetAtRisk = false
                    daemon.clearError()
                    win.say(strings.n("sheet.printed", pages))
                } else if (pages < 0) {
                    daemon.report(win.tr("sheet.printFailed"))
                }
            }

            function hide() {
                if (win.sheetAtRisk) win.leaveSheet(function() { sv.sheet = null })
                else sv.sheet = null
            }

            Submission {
                id: sheetForm
                name: win.tr("sheet.create")
                lost: win.tr("sheet.lost")
                // One on its way is as lost as one on show if the view goes.
                onWaitingChanged: win.sheetAtRisk = waiting
                onAccepted: function(reply) {
                    if (!reply.text) return
                    sv.sheet = reply
                    win.sheetAtRisk = true
                }
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 14
                Glyph { name: "lock"; color: theme.accent; size: 32 }
                Plain {
                    Layout.fillWidth: true
                    text: win.tr("sheet.title")
                    font.pixelSize: 22
                    font.weight: Font.DemiBold
                }
            }

            Card {
                Plain { Layout.fillWidth: true; text: win.tr("sheet.text") + " " + win.tr("sheet.without"); wrapMode: Text.Wrap }
                Plain { Layout.fillWidth: true; text: win.tr("sheet.warning"); color: theme.yellow; wrapMode: Text.Wrap }
                Refusal { form: sheetForm }
                Primary {
                    visible: !sv.sheet
                    enabled: !win.busy
                    text: win.tr("sheet.create")
                    onClicked: sv.create()
                }
            }

            Card {
                visible: !!sv.sheet
                Plain {
                    Layout.fillWidth: true
                    text: sv.lines.join("\n")
                    color: theme.dim
                    wrapMode: Text.Wrap
                }
                // Not on the paper: it is only so until one of them is back.
                Plain {
                    Layout.fillWidth: true
                    visible: !!(sv.sheet && sv.sheet.connected && !sv.sheet.connected.length)
                    text: win.tr("sheet.unreceived")
                    color: theme.yellow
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
                Plain {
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
                        onClicked: sv.hide()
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
            // The code being shown: the daemon client keeps it, to cancel it
            // whichever way it goes out of sight.
            readonly property var offer: daemon.code.payload ? Model.parseOffer(JSON.stringify(daemon.code)) : null
            property double tick: Date.now()
            property string joinError: ""
            property string useError: ""
            readonly property int remaining: offer ? Model.remainingSeconds(offer.expires, tick) : 0
            readonly property var grantable: win.folderList.filter(function(f) { return f.type !== "vault" })
            spacing: 18

            function toggle(id) {
                granted = granted.indexOf(id) < 0 ? granted.concat([id]) : granted.filter(function(other) { return other !== id })
            }

            // show asks for a code, with the trust and the folders chosen
            // above.
            function show() {
                daemon.showCode(Requests.pairing(untrusted, granted).body)
            }

            function adopt() {
                if (win.busy) return
                joinError = Requests.isJoinString(joinField.text) ? "" : win.tr("manager.badJoin")
                if (joinError === "") joinForm.send(Requests.adopt(joinField.text, untrusted, granted))
            }

            function use() {
                if (win.busy) return
                useError = Requests.isPairString(useField.text) ? "" : win.tr("desktop.badPair")
                if (useError === "") useForm.send(Requests.use(useField.text))
            }

            // met is for a device found with a pasted text, which has served.
            function met(field, device) {
                field.text = ""
                win.say(device && device.name ? win.tr("pair.done").arg(Model.clean(device.name)) : win.tr("done"))
            }

            // A code opens the group to whoever has it: none stays valid once
            // the view is gone.
            Component.onDestruction: daemon.dropCode()

            Timer { interval: 1000; repeat: true; running: !!pv.offer; triggeredOnStart: true; onTriggered: pv.tick = Date.now() }

            Connections {
                target: daemon
                function onCodeUsed(name) { win.say(win.tr("pair.done").arg(Model.clean(name))) }
                function onCodeLost() { daemon.report(win.tr("pair.lost")) }
            }

            Submission { id: joinForm; name: win.tr("manager.adopt"); onAccepted: function(reply) { pv.met(joinField, reply) } }
            Submission { id: useForm; name: win.tr("desktop.useButton"); onAccepted: function(reply) { pv.met(useField, reply) } }

            RowLayout {
                Layout.fillWidth: true
                spacing: 14
                Glyph { name: "devices"; color: theme.accent; size: 32 }
                Plain {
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
                    Check {
                        required property var modelData
                        text: Model.folderTitle(modelData)
                        checked: pv.granted.indexOf(modelData.id) >= 0
                        onClicked: pv.toggle(modelData.id)
                    }
                }
            }

            Primary {
                visible: !pv.offer
                enabled: !win.busy
                text: win.tr("manager.showCode")
                onClicked: pv.show()
            }

            // The code: to scan, or to paste on the other device.
            Card {
                visible: !!pv.offer
                Plain { Layout.fillWidth: true; text: win.tr("pair.scan"); wrapMode: Text.Wrap }
                QrCode { Layout.alignment: Qt.AlignHCenter; offer: pv.offer; faded: pv.remaining === 0 }
                Plain {
                    Layout.fillWidth: true
                    horizontalAlignment: Text.AlignHCenter
                    text: pv.remaining > 0 ? win.tr("pair.expires").arg(Model.formatCountdown(pv.remaining)) : win.tr("pair.expired")
                    color: pv.remaining > 0 ? theme.dim : theme.yellow
                }
                Plain {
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
                        enabled: !win.busy
                        text: win.tr("desktop.newCode")
                        onClicked: pv.show()
                    }
                    Button {
                        flat: true
                        text: win.tr("pair.cancel")
                        onClicked: daemon.dropCode()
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
                    readOnly: joinForm.waiting
                    placeholderText: win.tr("manager.joinPlaceholder")
                    onAccepted: pv.adopt()
                }
                Hint { visible: pv.joinError !== ""; text: pv.joinError; color: theme.red; leftPadding: 0 }
                Refusal { form: joinForm }
                Hint { visible: joinForm.waiting; text: win.tr("pair.meeting"); leftPadding: 0 }
                Button {
                    flat: true
                    enabled: !win.busy && joinField.text.trim() !== ""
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
                    readOnly: useForm.waiting
                    placeholderText: win.tr("desktop.usePlaceholder")
                    onAccepted: pv.use()
                }
                Hint { visible: pv.useError !== ""; text: pv.useError; color: theme.red; leftPadding: 0 }
                Refusal { form: useForm }
                Hint { visible: useForm.waiting; text: win.tr("pair.meeting"); leftPadding: 0 }
                Button {
                    flat: true
                    enabled: !win.busy && useField.text.trim() !== ""
                    text: win.tr("desktop.useButton")
                    onClicked: pv.use()
                }
            }
        }
    }

    // ======================================================= components
    // They only draw what they are given: nothing of the window is read from
    // inside them, so each could live in a file of its own.

    // Plain: every text of the window. Names, paths and messages come from
    // other devices: they are shown as they are written, never as markup,
    // which could rewrite a question or have the window fetch an address.
    component Plain: Label { textFormat: Text.PlainText }

    // Check: a box to tick, whose text is plain too.
    component Check: CheckBox {
        id: check
        contentItem: Plain {
            leftPadding: check.indicator.width + check.spacing
            text: check.text
            elide: Text.ElideRight
            verticalAlignment: Text.AlignVCenter
        }
    }

    // SectionTitle: the name of a part of the list.
    component SectionTitle: Plain {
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
    component Heading: Plain {
        Layout.fillWidth: true
        color: theme.dim
        font.pixelSize: 13
        font.weight: Font.DemiBold
    }

    // Hint: a quiet sentence, where there is nothing to list or to explain.
    component Hint: Plain {
        Layout.fillWidth: true
        width: parent ? parent.width : 0
        leftPadding: 16
        rightPadding: 16
        color: theme.dim
        wrapMode: Text.Wrap
    }

    // Refusal: why the daemon did not take a form, next to it.
    component Refusal: Hint {
        property Submission form: null
        visible: form.error !== ""
        text: Model.clean(form.error)
        color: theme.red
        leftPadding: 0
    }

    // Message: what the detail says when it has nothing to show.
    component Message: Plain {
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
        contentItem: Plain {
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
        contentItem: Plain {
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
                Plain { Layout.fillWidth: true; text: entry.title; elide: Text.ElideRight }
                Plain {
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
            Plain { Layout.fillWidth: true; visible: text !== ""; text: line.title; wrapMode: Text.Wrap }
            Plain {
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
