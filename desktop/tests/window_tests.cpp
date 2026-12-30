#include <QDesktopServices>
#include <QJsonArray>
#include <QJsonObject>
#include <QProcess>
#include <QQmlApplicationEngine>
#include <QQmlContext>
#include <QQmlError>
#include <QQuickItem>
#include <QQuickStyle>
#include <QQuickWindow>
#include <QScopeGuard>
#include <QSignalSpy>
#include <QStyleHints>
#include <QTcpServer>
#include <QTcpSocket>
#include <QTemporaryDir>
#include <QtTest>

#include <algorithm>
#include <functional>
#include <memory>

#include "app.h"
#include "fake_daemon.h"
#include "suites.h"

namespace {

// The window on the made-up group and its troubles, and a person at the
// mouse and the keyboard.
class Desk {
public:
    // prepare changes what the daemon says before the window asks.
    explicit Desk(const std::function<void(FakeDaemon &)> &prepare = {}, const QString &language = "fr")
        : fake(dir.filePath("api.sock")), strings(language), theme(dir.path()) {
        world(fake);
        if (prepare)
            prepare(fake);
        daemon = std::make_unique<Daemon>(dir.filePath("api.sock"));
        engine = std::make_unique<QQmlApplicationEngine>();
        QObject::connect(engine.get(), &QQmlEngine::warnings, engine.get(), [this](const QList<QQmlError> &list) {
            for (const QQmlError &warning : list)
                warnings << warning.toString();
        });
        exposeToQml(*engine, daemon.get(), &strings, &theme);
        engine->load(QUrl("qrc:/Main.qml"));
        window = qobject_cast<QQuickWindow *>(engine->rootObjects().value(0));
    }

    QString t(const QString &key) const { return strings.t(key); }

    void choose(const QString &view, const QString &id = {}) {
        QMetaObject::invokeMethod(window, "choose", Q_ARG(QVariant, view), Q_ARG(QVariant, id));
    }
    QString view() const { return window->property("view").toString(); }

    // everything is what the window draws, dialogs included.
    QList<QQuickItem *> everything() const {
        QList<QQuickItem *> found, left{window->contentItem()};
        while (!left.isEmpty()) {
            QQuickItem *item = left.takeFirst();
            if (!item->isVisible())
                continue;
            found << item;
            left += item->childItems();
        }
        return found;
    }

    // all lists the visible items whose property has this value: a button by
    // its text, an icon by its tip, a field by its placeholder.
    QList<QQuickItem *> all(const char *property, const QString &value) const {
        QList<QQuickItem *> found;
        for (QQuickItem *item : everything())
            if (item->property(property).toString() == value)
                found << item;
        return found;
    }
    QQuickItem *button(const QString &text) const {
        for (QQuickItem *item : all("text", text))
            if (item->inherits("QQuickAbstractButton"))
                return item;
        return nullptr;
    }
    QQuickItem *icon(const QString &tip) const { return all("tip", tip).value(0); }
    QQuickItem *field(const QString &placeholder) const { return all("placeholderText", placeholder).value(0); }
    bool says(const QString &text) const {
        for (QQuickItem *item : everything())
            if (item->property("text").toString().contains(text))
                return true;
        return false;
    }

    // place is the middle of an item, brought on the screen first. A picture
    // has everything laid out: a view that has just opened is not, yet.
    QPoint place(QQuickItem *item) const {
        window->grabWindow();
        for (QQuickItem *parent = item->parentItem(); parent; parent = parent->parentItem())
            if (parent->inherits("QQuickFlickable")) {
                const qreal y = item->mapToItem(parent->property("contentItem").value<QQuickItem *>(), QPointF()).y();
                const qreal most = qMax(0.0, parent->property("contentHeight").toReal() - parent->height());
                parent->setProperty("contentY", qBound(0.0, y - parent->height() / 2, most));
            }
        return item->mapToScene(QPointF(item->width() / 2, item->height() / 2)).toPoint();
    }
    void click(QQuickItem *item) const {
        QVERIFY(item);
        QTest::mouseClick(window, Qt::LeftButton, {}, place(item));
    }

    void type(QQuickItem *field, const QString &text) const {
        QVERIFY(field);
        click(field);
        QTRY_VERIFY(field->hasActiveFocus());
        QTest::keyClick(window, Qt::Key_A, Qt::ControlModifier);
        for (const QChar c : text)
            QTest::keyClick(window, c.toLatin1());
        QCOMPARE(field->property("text").toString(), text);
    }

    // stop has the daemon out of reach, until start.
    void stop() const { QVERIFY(QFile::rename(dir.filePath("api.sock"), dir.filePath("stopped.sock"))); }
    void start() const { QVERIFY(QFile::rename(dir.filePath("stopped.sock"), dir.filePath("api.sock"))); }

    // refreshed waits for the window to have read what the daemon says now.
    void refreshed() {
        const int before = fake.count("GET /devices");
        QSignalSpy read(daemon.get(), &Daemon::changed);
        QJsonObject status = QJsonDocument::fromJson(fake.said("GET /status")).object();
        status["name"] = QString("bureau %1").arg(before);
        fake.reply("GET /status", json(status));
        daemon->refresh();
        QTRY_COMPARE(daemon->overview()["status"].toObject()["name"].toString(), status["name"].toString());
        QCoreApplication::processEvents();
    }

    QTemporaryDir dir;
    FakeDaemon fake;
    Catalog strings;
    Theme theme;
    std::unique_ptr<Daemon> daemon;
    std::unique_ptr<QQmlApplicationEngine> engine;
    QQuickWindow *window = nullptr;
    QStringList warnings;
};

const char DOCUMENTS[] = "documents-k3x9a";
const char OFFERED[] = "photos-7hq2m";
const char NODE[] = "NOEU-D4AA-BBBB-CCCC-DDDD-EEEE-FFFF-GGGG-HHHH-IIII-JJJJ-KKKK-LLLL";

// changed reads a reply of the made-up daemon, for edit to change it.
template <typename Edit>
void change(FakeDaemon &fake, const char *part, const Edit &edit) {
    const QByteArray route = QByteArray("GET /") + part;
    QJsonDocument said = QJsonDocument::fromJson(fake.said(route));
    if (said.isArray()) {
        QJsonArray list = said.array();
        for (qsizetype i = 0; i < list.size(); i++) {
            QJsonObject one = list[i].toObject();
            edit(one);
            list[i] = one;
        }
        fake.reply(route, jsonList(list));
    } else {
        QJsonObject one = said.object();
        edit(one);
        fake.reply(route, json(one));
    }
}

// Printer.printSheet, without a dialog nor paper.
class FakePrinter : public QObject {
    Q_OBJECT

public:
    int pages = 0;
    QStringList lines;
    QString text, footer;

    Q_INVOKABLE int printSheet(const QString &, const QStringList &lines, const QString &text, const QStringList &, const QString &footer) {
        this->lines = lines;
        this->text = text;
        this->footer = footer;
        return pages;
    }
};

QByteArray pairingCode() {
    QJsonObject offer = QJsonDocument::fromJson(fixture("pairing.json")).object();
    offer["expires"] = QDateTime::currentDateTimeUtc().addSecs(300).toString(Qt::ISODate);
    return json(offer);
}

} // namespace

class WindowTests : public QObject {
    Q_OBJECT

private slots:
    void initTestCase() { QQuickStyle::setStyle("Material"); }

    // The path typed for an offered folder is the one that is sent, whatever
    // the window learns from the daemon in the meantime: the folder would
    // otherwise mix with what is already in the suggested one.
    void typedPathStays() {
        Desk desk;
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("offered", OFFERED);
        QQuickItem *path = desk.field(desk.t("addFolder.path"));
        QVERIFY(path);
        QCOMPARE(path->property("text").toString(), QString("~/Photos"));
        desk.type(path, "/mnt/data/photos");
        desk.refreshed();
        QCOMPARE(path->property("text").toString(), QString("/mnt/data/photos"));

        // The device that offers it goes away for a moment.
        const QByteArray offering = desk.fake.said("GET /status");
        change(desk.fake, "status", [](QJsonObject &status) { status["offered"] = QJsonArray(); });
        desk.refreshed();
        desk.fake.reply("GET /status", offering);
        desk.refreshed();
        path = desk.field(desk.t("addFolder.path"));
        QVERIFY(path);
        QCOMPARE(path->property("text").toString(), QString("/mnt/data/photos"));

        desk.fake.reply("POST /folders", "{}");
        desk.click(path);
        QTest::keyClick(desk.window, Qt::Key_Return);
        QTRY_COMPARE(desk.fake.count("POST /folders"), 1);
        QCOMPARE(desk.fake.body("POST /folders")["path"].toString(), QString("/mnt/data/photos"));
    }

    // A path typed for one folder is not proposed for another.
    void eachOfferHasItsOwnPath() {
        Desk desk([](FakeDaemon &fake) {
            change(fake, "status", [](QJsonObject &status) {
                QJsonArray offered = status["offered"].toArray();
                QJsonObject other = offered[0].toObject();
                other["id"] = "notes-1a2b3";
                other["label"] = "Notes";
                offered.append(other);
                status["offered"] = offered;
            });
        });
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("offered", OFFERED);
        desk.type(desk.field(desk.t("addFolder.path")), "/mnt/data/photos");
        desk.choose("offered", "notes-1a2b3");
        QTRY_VERIFY(desk.field(desk.t("addFolder.path")));
        QCOMPARE(desk.field(desk.t("addFolder.path"))->property("text").toString(), QString("~/Notes"));
    }

    // Names, paths and messages come from the other devices, one of which may
    // be a server nobody trusts: they are text, never markup, which could
    // rewrite a question or have the window fetch an address.
    void namesAreNotMarkup() {
        QTcpServer server;
        QVERIFY(server.listen(QHostAddress::LocalHost));
        QByteArrayList asked;
        connect(&server, &QTcpServer::newConnection, this, [&] {
            while (QTcpSocket *socket = server.nextPendingConnection())
                connect(socket, &QTcpSocket::readyRead, this, [&asked, socket] {
                    asked << socket->readAll().left(200);
                    socket->disconnectFromHost();
                });
        });
        int number = 0;
        const auto hostile = [&](const QString &name) {
            return QString("%1<br><b>Mise à jour requise</b><img src='http://127.0.0.1:%2/%3'>").arg(name).arg(server.serverPort()).arg(++number);
        };
        Desk desk([&](FakeDaemon &fake) {
            change(fake, "status", [&](QJsonObject &status) {
                status["name"] = hostile("bureau");
                QJsonArray problems, offered;
                for (const QJsonValue &value : status["problems"].toArray()) {
                    QJsonObject problem = value.toObject();
                    problem["message"] = hostile("message");
                    if (problem.contains("name"))
                        problem["name"] = hostile("fichier");
                    problems.append(problem);
                }
                problems.append(QJsonObject{{"level", "warning"}, {"kind", hostile("genre")}, {"message", hostile("m")},
                                            {"source", NODE}, {"sourceName", hostile("source")}, {"device", NODE}});
                for (const QJsonValue &value : status["offered"].toArray()) {
                    QJsonObject folder = value.toObject();
                    folder["label"] = hostile("photos");
                    offered.append(folder);
                }
                status["problems"] = problems;
                status["offered"] = offered;
            });
            change(fake, "folders", [&](QJsonObject &folder) {
                folder["label"] = hostile("dossier");
                folder["path"] = "/home/moi/" + hostile("chemin");
                folder["type"] = "sendreceive";
            });
            change(fake, "devices", [&](QJsonObject &device) {
                device["name"] = hostile("appareil");
                device["address"] = hostile("adresse");
                device["addresses"] = QJsonArray{hostile("adresse")};
            });
        });
        QTRY_VERIFY(desk.daemon->online());
        desk.fake.reply("POST /pairing/use", json({{"error", hostile("refus")}}), 400);
        desk.fake.reply("POST /folders/" + QByteArray(DOCUMENTS) + "/pause", json({{"error", hostile("refus")}}), 400);

        // Everything that shows a received text, in each view, shows it as it
        // is written.
        int shown = 0;
        const auto look = [&](const char *where) {
            QCoreApplication::processEvents();
            desk.window->grabWindow();
            for (QQuickItem *item : desk.everything()) {
                if (!item->property("text").toString().contains('<') || !item->property("textFormat").isValid())
                    continue;
                shown++;
                QVERIFY2(item->property("textFormat").toInt() == Qt::PlainText,
                         qPrintable(QString("%1: %2 %3").arg(where, item->metaObject()->className(), item->property("text").toString())));
            }
        };
        look("the list");
        desk.choose("folder", DOCUMENTS);
        look("a folder");
        desk.click(desk.button(desk.t("action.pause")));
        QTRY_VERIFY(!desk.daemon->error().isEmpty());
        look("an error");
        desk.choose("device", NODE);
        look("a device");
        desk.click(desk.button(desk.t("manager.revoke")));
        QTRY_VERIFY(desk.button(desk.t("manager.revokeButton")));
        look("a question");
        QTest::keyClick(desk.window, Qt::Key_Escape);
        QTRY_VERIFY(!desk.button(desk.t("manager.revokeButton")));
        desk.choose("offered", OFFERED);
        look("an offered folder");
        // A folder picked here can have been named by another device.
        desk.choose("new-folder");
        desk.field(desk.t("manager.path"))->setProperty("text", "/home/moi/<b>dossier");
        look("a new folder");
        desk.choose("pair");
        look("pairing");
        desk.field(desk.t("desktop.usePlaceholder"))->setProperty("text", "x://pair?v=1&id=abc&t=def");
        QTRY_VERIFY(desk.button(desk.t("desktop.useButton"))->isEnabled());
        desk.click(desk.button(desk.t("desktop.useButton")));
        QTRY_COMPARE(desk.fake.count("POST /pairing/use"), 1);
        QTRY_VERIFY(desk.says("refus"));
        look("a refused form");
        QVERIFY(shown > 20);
        QTest::qWait(300);
        QVERIFY2(asked.isEmpty(), asked.join('\n').constData());
    }

    // A pairing code opens the group to whoever has it: none is left valid
    // once it is out of sight. A new one replaces the one before.
    void newCodeCancelsTheOneBefore() {
        Desk desk;
        desk.fake.reply("POST /pairing", pairingCode());
        desk.fake.reply("DELETE /pairing", "{}");
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("pair");
        desk.click(desk.button(desk.t("manager.showCode")));
        QTRY_VERIFY(desk.button(desk.t("desktop.newCode")));
        QTRY_VERIFY(desk.button(desk.t("desktop.newCode"))->isEnabled());
        desk.fake.hold("GET /devices");
        desk.click(desk.button(desk.t("desktop.newCode")));
        QTRY_COMPARE(desk.fake.count("POST /pairing"), 2);
        QCOMPARE(pairingRequests(desk.fake), QByteArrayList({"POST", "DELETE", "POST"}));

        // Used, it is spent: there is nothing to cancel. The device is named,
        // even while the window is busy with something else.
        QTRY_VERIFY(desk.button(desk.t("desktop.newCode")));
        QTRY_VERIFY(desk.fake.followed());
        QTRY_VERIFY(desk.window->property("slow").toBool());
        desk.fake.publish(json({{"id", 1}, {"type", "device-paired"}, {"name", "tablette"},
                                {"time", QDateTime::currentDateTimeUtc().toString(Qt::ISODateWithMs)}}));
        QTRY_VERIFY(desk.button(desk.t("manager.showCode")));
        QVERIFY(desk.says(desk.t("pair.done").arg("tablette")));
        desk.fake.release("GET /devices");
        desk.choose({});
        desk.refreshed();
        QCOMPARE(desk.fake.count("DELETE /pairing"), 1);
    }

    // The other device would be refused, with nothing here to say why.
    void codeOfADaemonThatStartedAgain() {
        Desk desk;
        desk.fake.reply("POST /pairing", pairingCode());
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("pair");
        desk.click(desk.button(desk.t("manager.showCode")));
        QTRY_VERIFY(desk.says("MADEUPFORTHETESTS"));
        QTRY_VERIFY(!desk.daemon->busy());
        desk.fake.startedAt(QDateTime::currentDateTime().addMSecs(1));
        desk.refreshed();
        QVERIFY(!desk.says("MADEUPFORTHETESTS"));
        QVERIFY(desk.says(QString::fromUtf8("Le démon a redémarré : le code d'avant ne vaut plus rien. Affichez-en un autre.")));
        QTRY_VERIFY(desk.button(desk.t("manager.showCode"))->isEnabled());
        desk.click(desk.button(desk.t("manager.showCode")));
        QTRY_VERIFY(desk.says("MADEUPFORTHETESTS"));
        QVERIFY(!desk.says(QString::fromUtf8("Le démon a redémarré")));
        QCOMPARE(desk.fake.count("DELETE /pairing"), 0);
    }

    void leavingBeforeTheCodeComes() {
        Desk desk;
        desk.fake.reply("POST /pairing", pairingCode());
        desk.fake.reply("DELETE /pairing", "{}");
        desk.fake.hold("POST /pairing");
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("pair");
        desk.click(desk.button(desk.t("manager.showCode")));
        QTRY_COMPARE(desk.fake.count("POST /pairing"), 1);
        desk.choose({});
        QCOMPARE(desk.fake.count("DELETE /pairing"), 0);
        desk.fake.release("POST /pairing");
        QTRY_COMPARE(desk.fake.count("DELETE /pairing"), 1);
    }

    // The same when the application is closed, whichever way: it has the code
    // cancelled before it ends, and one that was on its way too.
    void closingTheApplicationCancelsTheCode_data() {
        QTest::addColumn<QString>("gesture");
        QTest::newRow("the window is closed") << "close";
        QTest::newRow("Ctrl+Q") << "quit";
        QTest::newRow("before the code comes") << "hurry";
    }
    void closingTheApplicationCancelsTheCode() {
        QFETCH(QString, gesture);
#if defined(Q_OS_MACOS)
        if (gesture != "quit")
            QSKIP("the application stays in the menu bar: windowOnAMac");
#endif
        QTemporaryDir dir;
        FakeDaemon fake(dir.filePath("api.sock"));
        world(fake);
        fake.reply("POST /pairing", pairingCode());
        fake.reply("DELETE /pairing", "{}");
        QProcess program;
        program.setProcessChannelMode(QProcess::ForwardedChannels);
        program.start(QCoreApplication::applicationFilePath(),
                      {"--application", gesture, "--socket", dir.filePath("api.sock"), "--view", "pair", "--language", "fr"});
        QVERIFY(program.waitForStarted());
        QTRY_COMPARE_WITH_TIMEOUT(program.state(), QProcess::NotRunning, 60000);
        QCOMPARE(program.exitStatus(), QProcess::NormalExit);
        QCOMPARE(program.exitCode(), 0);
        QCOMPARE(pairingRequests(fake), QByteArrayList({"POST", "DELETE"}));
    }

    // The daemon refuses a folder: what was typed is still there, with the
    // reason next to it, and nothing says that the folder is on its way.
    void refusedFolderKeepsTheForm() {
        Desk desk;
        const QString reason = "folder x: path overlaps folder documents-k3x9a";
        desk.fake.reply("POST /folders", json({{"error", reason}}), 400);
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("new-folder");
        QQuickItem *path = desk.field(desk.t("manager.path"));
        QVERIFY(path);
        desk.type(path, "/home/moi/Documents/projets");
        QQuickItem *name = desk.field(desk.t("manager.nameDefault").arg("projets"));
        QVERIFY(name);
        desk.type(name, "Mes projets");
        QTest::keyClick(desk.window, Qt::Key_Return);
        QTRY_VERIFY(desk.says(reason));
        QCOMPARE(desk.view(), QString("new-folder"));
        QVERIFY(!desk.says(desk.t("manager.gone")));
        QCOMPARE(desk.field(desk.t("manager.path"))->property("text").toString(), QString("/home/moi/Documents/projets"));
        QCOMPARE(desk.field(desk.t("manager.nameDefault").arg("projets"))->property("text").toString(), QString("Mes projets"));

        // Corrected, it goes through, and its folder opens.
        desk.fake.reply("POST /folders", "{}");
        desk.type(path, "/home/moi/projets");
        QTRY_VERIFY(desk.button(desk.t("manager.create"))->isEnabled());
        desk.click(desk.button(desk.t("manager.create")));
        QTRY_COMPARE(desk.view(), QString("folder"));
        QCOMPARE(desk.window->property("viewId").toString(), desk.fake.body("POST /folders")["id"].toString());
        QVERIFY(!desk.says(reason));
    }

    void refusedOfferKeepsTheForm() {
        Desk desk;
        const QString reason = "path is not absolute";
        desk.fake.reply("POST /folders", json({{"error", reason}}), 400);
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("offered", OFFERED);
        QQuickItem *path = desk.field(desk.t("addFolder.path"));
        desk.type(path, "photos");
        desk.click(desk.button(desk.t("action.accept")));
        QTRY_VERIFY(desk.says(reason));
        QCOMPARE(desk.view(), QString("offered"));
        QCOMPARE(desk.field(desk.t("addFolder.path"))->property("text").toString(), QString("photos"));
        desk.fake.reply("POST /folders", "{}");
        QTRY_VERIFY(desk.button(desk.t("action.accept"))->isEnabled());
        desk.click(desk.button(desk.t("action.accept")));
        QTRY_COMPARE(desk.view(), QString("folder"));
    }

    // Meeting a device may take a minute: the window says that it is at it,
    // takes no second request, and keeps the text until it was of use.
    void joiningTakesTime() {
        Desk desk;
        const QString code = "x://pair?v=1&id=abc&t=def";
        desk.fake.reply("POST /pairing/use", json({{"error", "no address of the device answered"}}), 502);
        desk.fake.hold("POST /pairing/use");
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("pair");
        QQuickItem *field = desk.field(desk.t("desktop.usePlaceholder"));
        QVERIFY(field);
        desk.click(field);
        field->setProperty("text", code);
        desk.click(desk.button(desk.t("desktop.useButton")));
        QTRY_COMPARE(desk.fake.count("POST /pairing/use"), 1);
        QCOMPARE(field->property("text").toString(), code);
        QVERIFY(!desk.button(desk.t("desktop.useButton"))->isEnabled());
        QVERIFY(!desk.button(desk.t("manager.showCode"))->isEnabled());
        QTRY_VERIFY(desk.says(desk.t("pair.meeting")));
        desk.click(field);
        QTest::keyClick(desk.window, Qt::Key_Return);
        desk.refreshed();
        QCOMPARE(desk.fake.count("POST /pairing/use"), 1);

        desk.fake.release("POST /pairing/use");
        QTRY_VERIFY(desk.says("no address of the device answered"));
        QCOMPARE(field->property("text").toString(), code);
        QVERIFY(!desk.says(desk.t("pair.meeting")));

        desk.fake.reply("POST /pairing/use", "{}");
        QTRY_VERIFY(desk.button(desk.t("desktop.useButton"))->isEnabled());
        desk.click(desk.button(desk.t("desktop.useButton")));
        QTRY_COMPARE(field->property("text").toString(), QString());
        QVERIFY(!desk.says("no address of the device answered"));
    }

    // Two clicks in a row are one action, even when the list has moved up
    // under the second one: it would decide of another file.
    void doubleClickActsOnce() {
        // Long enough for a busy computer to have read the list in between.
        QStyleHints *hints = QGuiApplication::styleHints();
        const auto restore = qScopeGuard([hints, usual = hints->mouseDoubleClickInterval()] { hints->setMouseDoubleClickInterval(usual); });
        hints->setMouseDoubleClickInterval(2000);
        Desk desk;
        const auto conflicts = [](FakeDaemon &fake, int first) {
            change(fake, "status", [first](QJsonObject &status) {
                QJsonArray problems;
                for (int i = first; i < 4; i++)
                    problems.append(QJsonObject{{"level", "warning"}, {"kind", "conflict"}, {"action", "resolve-conflict"},
                                                {"folder", DOCUMENTS}, {"name", QString("note%1.conflict-PHONE-20260101.txt").arg(i)}});
                status["problems"] = problems;
            });
        };
        conflicts(desk.fake, 1);
        desk.fake.reply("POST /conflicts/resolve", "{}");
        QTRY_VERIFY(desk.daemon->online());
        QTRY_VERIFY(desk.icon(desk.t("action.keepOriginal")));
        const QPoint at = desk.place(desk.icon(desk.t("action.keepOriginal")));
        conflicts(desk.fake, 2);
        QTest::mouseClick(desk.window, Qt::LeftButton, {}, at);
        QTRY_COMPARE(desk.daemon->overview()["status"].toObject()["problems"].toArray().size(), 2);
        QTest::mouseClick(desk.window, Qt::LeftButton, {}, at);
        desk.refreshed();
        QCOMPARE(desk.fake.count("POST /conflicts/resolve"), 1);
        QCOMPARE(desk.fake.body("POST /conflicts/resolve")["name"].toString(), QString("note1.conflict-PHONE-20260101.txt"));

        // A moment later it is a new decision.
        QTRY_VERIFY(desk.icon(desk.t("action.keepOriginal"))->isEnabled());
        QTest::mouseClick(desk.window, Qt::LeftButton, {}, at);
        QTRY_COMPARE(desk.fake.count("POST /conflicts/resolve"), 2);
        QCOMPARE(desk.fake.body("POST /conflicts/resolve")["name"].toString(), QString("note2.conflict-PHONE-20260101.txt"));
    }

    // Of a file that was deleted since, there is only the copy to keep.
    void conflictWithoutItsFile() {
        Desk desk;
        change(desk.fake, "status", [](QJsonObject &status) {
            status["problems"] = QJsonArray{QJsonObject{{"level", "warning"}, {"kind", "conflict"}, {"action", "resolve-conflict"},
                {"folder", DOCUMENTS}, {"name", "note.conflict-PHONE-20260101.txt"}, {"originalGone", true}}};
        });
        desk.fake.reply("POST /conflicts/resolve", "{}");
        QTRY_VERIFY(desk.icon(desk.t("action.keepConflict")));
        QVERIFY(!desk.icon(desk.t("action.keepOriginal")));
        QVERIFY(!desk.icon(desk.t("action.keepBoth")));
        QVERIFY(desk.says(desk.t("conflict.alone")));
        desk.click(desk.icon(desk.t("action.keepConflict")));
        QTRY_COMPARE(desk.fake.body("POST /conflicts/resolve")["keep"].toString(), QString("conflict"));
    }

    // What is changed in a receive-only folder stays there: it is up to date,
    // and its view says how many changes there are, and why they are not sent.
    void changesThatAreNotSent() {
        const auto edit = [](int changes) {
            return [changes](QJsonObject &folder) {
                if (folder["id"].toString() == OFFERED)
                    folder["receiveOnlyChanges"] = changes;
            };
        };
        Desk desk([](FakeDaemon &fake) { world(fake, "healthy/"); });
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("folder", OFFERED);
        const QString why = desk.t("manager.typeHelp.receiveonly");
        QVERIFY(desk.says(desk.t("type.receiveonly")));
        QVERIFY(!desk.says(why));
        QVERIFY(!desk.says(QString::fromUtf8("non envoyé")));
        change(desk.fake, "folders", edit(3));
        desk.refreshed();
        // In the list, and in the view.
        const QString said = QString::fromUtf8("à jour · 3 changements non envoyés · ");
        QTRY_VERIFY(desk.says(said));
        const QList<QQuickItem *> items = desk.everything();
        QCOMPARE(std::count_if(items.begin(), items.end(), [&](QQuickItem *item) { return item->property("text").toString().contains(said); }), 2);
        QVERIFY(desk.says(why));
        change(desk.fake, "folders", edit(1));
        desk.refreshed();
        QTRY_VERIFY(desk.says(QString::fromUtf8("à jour · 1 changement non envoyé · ")));
    }

    // Applying a mass deletion is asked first, with the number of files, from
    // the list as from the folder; the number goes with the answer, for the
    // daemon to refuse if more wait by then.
    void massDeletionIsAskedFirst_data() {
        QTest::addColumn<bool>("fromTheList");
        QTest::newRow("the list") << true;
        QTest::newRow("the folder") << false;
    }
    void massDeletionIsAskedFirst() {
        QFETCH(bool, fromTheList);
        const QByteArray route = QByteArray("POST /folders/") + DOCUMENTS + "/confirm-deletions";
        Desk desk([](FakeDaemon &fake) {
            change(fake, "status", [](QJsonObject &status) {
                status["problems"] = QJsonArray{QJsonObject{{"level", "error"}, {"kind", "mass-deletion"}, {"folder", DOCUMENTS},
                    {"message", "12 deletions wait for a confirmation"}, {"action", "confirm-deletions"}}};
            });
        });
        desk.fake.reply(route, "{}");
        QTRY_VERIFY(desk.daemon->online());
        if (!fromTheList)
            desk.choose("folder", DOCUMENTS);
        const auto confirm = [&] {
            desk.click(fromTheList ? desk.icon(desk.t("action.confirmDeletions")) : desk.button(desk.t("action.confirmDeletions")));
        };
        confirm();
        QTRY_VERIFY(desk.button(desk.t("manager.deletionsButton")));
        QVERIFY(desk.says(desk.strings.n("manager.deletionsConfirm", 12).arg("Documents")));
        desk.click(desk.button(desk.t("pair.cancel")));
        QTRY_VERIFY(!desk.button(desk.t("manager.deletionsButton")));
        desk.refreshed();
        QCOMPARE(desk.fake.count(route), 0);

        confirm();
        QTRY_VERIFY(desk.button(desk.t("manager.deletionsButton")));
        const QPoint at = desk.place(desk.button(desk.t("manager.deletionsButton")));
        QTest::mouseClick(desk.window, Qt::LeftButton, {}, at);
        QTest::mouseClick(desk.window, Qt::LeftButton, {}, at);
        QTRY_COMPARE(desk.fake.count(route), 1);
        QCOMPARE(desk.fake.body(route)["count"].toInt(), 12);
        QTRY_VERIFY(!desk.button(desk.t("manager.deletionsButton")));
        desk.refreshed();
        QCOMPARE(desk.fake.count(route), 1);
    }

    // Version 0.14.4 does not read the number, and applies all that waits.
    void deletionsWaitForANewerDaemon_data() { massDeletionIsAskedFirst_data(); }
    void deletionsWaitForANewerDaemon() {
        QFETCH(bool, fromTheList);
        Desk desk([](FakeDaemon &fake) {
            change(fake, "status", [](QJsonObject &status) {
                status.remove("api");
                status["problems"] = QJsonArray{QJsonObject{{"level", "error"}, {"kind", "mass-deletion"}, {"folder", DOCUMENTS},
                    {"message", "12 deletions wait for a confirmation"}, {"action", "confirm-deletions"}}};
            });
        });
        QTRY_VERIFY(desk.daemon->online());
        if (!fromTheList)
            desk.choose("folder", DOCUMENTS);
        desk.click(fromTheList ? desk.icon(desk.t("action.confirmDeletions")) : desk.button(desk.t("action.confirmDeletions")));
        QTRY_VERIFY(desk.says(QString::fromUtf8("Le démon en cours est plus ancien que cette commande : redémarrez-le, puis recommencez.")));
        QVERIFY(!desk.button(desk.t("manager.deletionsButton")));
        desk.refreshed();
        QCOMPARE(desk.fake.count(QByteArray("POST /folders/") + DOCUMENTS + "/confirm-deletions"), 0);
    }

    // The files that a node alone keeps go with it: that is asked first, and
    // not offered for what another device waits for.
    void givingUpANodeIsAskedFirst() {
        const QByteArray route = "POST /problems/dismiss";
        const QJsonObject waiting{{"kind", "restore-pending"}, {"device", NODE}};
        Desk desk([&](FakeDaemon &fake) {
            change(fake, "status", [&](QJsonObject &status) {
                QJsonObject here = waiting, elsewhere = waiting;
                here["action"] = elsewhere["action"] = "give-up-node";
                elsewhere["source"] = PHONE;
                status["problems"] = QJsonArray{here, elsewhere};
            });
        });
        desk.fake.reply(route, "{\"removed\":1}");
        QTRY_VERIFY(desk.daemon->online());
        const QString button = QString::fromUtf8("Ne plus attendre ce nœud");
        const auto ask = [&] {
            QTRY_VERIFY(desk.icon(button));
            QCOMPARE(desk.all("tip", button).size(), 1);
            QTRY_VERIFY(desk.icon(button)->isEnabled());
            desk.click(desk.icon(button));
            QTRY_VERIFY(desk.button(button));
        };
        ask();
        QVERIFY(desk.says(QString::fromUtf8("Ne plus attendre coffre ? Les fichiers que lui seul garde ne reviendront pas : "
                                            "il faudra présenter de nouveau la fiche de secours.")));
        desk.click(desk.button(desk.t("pair.cancel")));
        QTRY_VERIFY(!desk.button(button));
        desk.refreshed();
        QCOMPARE(desk.fake.count(route), 0);

        ask();
        desk.click(desk.button(button));
        QTRY_COMPARE(desk.fake.count(route), 1);
        QCOMPARE(desk.fake.body(route), waiting);
        QTRY_VERIFY(desk.says("coffre n'est plus attendu."));
    }

    // A device that could not be removed is still in the group, and still gets
    // what is shared with it. Its view is gone by then: the window says which
    // one it is, until someone has read it.
    void failedRemovalIsSaidUntilRead() {
        Desk desk([](FakeDaemon &fake) { world(fake, "healthy/"); });
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("device", PHONE);
        desk.click(desk.button(desk.t("manager.revoke")));
        QTRY_VERIFY(desk.button(desk.t("manager.revokeButton")));
        desk.stop();
        desk.click(desk.button(desk.t("manager.revokeButton")));
        const QString said = QString::fromUtf8("téléphone n'a pas été retiré du groupe : impossible de joindre le démon");
        QTRY_VERIFY(desk.says(said));
        QCOMPARE(desk.view(), QString());
        QTRY_VERIFY(!desk.button(desk.t("manager.revokeButton")));
        QTRY_VERIFY(!desk.daemon->online());
        desk.start();
        desk.daemon->refresh();
        QTRY_VERIFY(desk.daemon->online());
        desk.refreshed();
        QVERIFY(desk.says(said));
        desk.click(desk.icon(desk.t("action.dismiss")));
        QTRY_VERIFY(!desk.says(said));

        // Refused, it is named too.
        desk.fake.reply(QByteArray("DELETE /devices/") + PHONE, json({{"error", "no space left on device"}}), 500);
        desk.choose("device", PHONE);
        QTRY_VERIFY(desk.button(desk.t("manager.revoke"))->isEnabled());
        desk.click(desk.button(desk.t("manager.revoke")));
        QTRY_VERIFY(desk.button(desk.t("manager.revokeButton")));
        desk.click(desk.button(desk.t("manager.revokeButton")));
        QTRY_VERIFY(desk.says(desk.t("manager.revoke") + QString::fromUtf8(" · téléphone : no space left on device")));
    }

    // Out of the group, this computer only takes a device off its own list, but
    // for the one that removed it.
    void removalForThisOneOnly() {
        Desk desk([](FakeDaemon &fake) { world(fake, "healthy/"); });
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("device", PHONE);
        QVERIFY(desk.says(desk.t("manager.revokeHelp")));
        change(desk.fake, "status", [](QJsonObject &status) {
            status["problems"] = QJsonArray{QJsonObject{{"level", "warning"}, {"kind", "self-revoked"},
                                                        {"device", NODE}, {"message", "revoked"}, {"action", "dismiss"}}};
        });
        desk.refreshed();
        const QString why = QString::fromUtf8("Cet ordinateur ne fait plus partie du groupe");
        QTRY_VERIFY(desk.says(why));
        QVERIFY(!desk.says(desk.t("manager.revokeHelp")));
        desk.click(desk.button(QString::fromUtf8("Retirer d'ici")));
        QTRY_VERIFY(desk.says(QString::fromUtf8("Retirer « téléphone » d'ici ? ") + why));
        desk.click(desk.button(desk.t("manager.revokeButton")));
        QTRY_COMPARE(desk.fake.count(QByteArray("DELETE /devices/") + PHONE), 1);
        QTRY_VERIFY(!desk.button(desk.t("manager.revokeButton")));
        desk.choose("device", NODE);
        QVERIFY(desk.says(desk.t("manager.revokeHelp")));
        QVERIFY(desk.button(desk.t("manager.revoke")));
    }

    // Escape answers no to the question, and leaves the form under it.
    void escapeClosesTheQuestionOnly() {
        Desk desk;
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("offered", OFFERED);
        desk.type(desk.field(desk.t("addFolder.path")), "/mnt/data/photos");
        desk.click(desk.button(desk.t("manager.ignore")));
        QTRY_VERIFY(desk.button(desk.t("manager.ignoreButton")));
        QTest::keyClick(desk.window, Qt::Key_Escape);
        QTRY_VERIFY(!desk.button(desk.t("manager.ignoreButton")));
        QCOMPARE(desk.view(), QString("offered"));
        QCOMPARE(desk.field(desk.t("addFolder.path"))->property("text").toString(), QString("/mnt/data/photos"));
        for (const FakeDaemon::Hit &hit : std::as_const(desk.fake.hits))
            QVERIFY(!hit.path.endsWith("/ignore"));
    }

    // There may be thousands of files in trouble, and the window makes its rows
    // anew at each change: some are shown, with how many others there are, and
    // the problems of another kind are not hidden behind them.
    void longListsAreCut() {
        Desk desk;
        QTRY_VERIFY(desk.daemon->online());
        change(desk.fake, "status", [](QJsonObject &status) {
            QJsonArray problems;
            for (int i = 0; i < 300; i++)
                problems.append(QJsonObject{{"level", "warning"}, {"kind", "file-error"}, {"folder", DOCUMENTS},
                                            {"name", QString("photos/IMG_%1.jpg").arg(i)}, {"message", "permission denied"}});
            for (int i = 0; i < 200; i++)
                problems.append(QJsonObject{{"level", "warning"}, {"kind", "conflict"}, {"action", "resolve-conflict"}, {"folder", DOCUMENTS},
                                            {"name", QString("note%1.conflict-PHONE-20260101.txt").arg(i)}});
            problems.append(QJsonObject{{"level", "error"}, {"kind", "root-missing"}, {"folder", "musique-p0d4z"}});
            status["problems"] = problems;
        });
        desk.refreshed();
        QTRY_COMPARE(desk.window->property("stateText").toString(), desk.strings.n("state.problem", 501));
        QTRY_VERIFY(desk.icon(desk.t("action.keepBoth")));
        QCOMPARE(desk.all("tip", desk.t("action.keepBoth")).size(), 20);
        QVERIFY(desk.says(desk.t("problem.root-missing")));
        QVERIFY(desk.says(desk.t("problem.more").arg(280)));
        QVERIFY(desk.says(desk.t("problem.more").arg(180)));
    }

    // The folder that opens is the one with that name, "#" and "?" included.
    void opensTheRightFolder_data() {
        QTest::addColumn<QString>("path");
        for (const char *path : {"/home/moi/Cours C#", "/home/moi/Quoi ? 2024", "/home/moi/50% fini", "/home/moi/été;a&b=c+d"})
            QTest::newRow(path) << path;
    }
    void opensTheRightFolder() {
        QFETCH(QString, path);
        Desk desk([&](FakeDaemon &fake) { change(fake, "folders", [&](QJsonObject &folder) { folder["path"] = path; }); });
        QTRY_VERIFY(desk.daemon->online());
        opened.clear();
        QDesktopServices::setUrlHandler("file", this, "open");
        desk.choose("folder", DOCUMENTS);
        desk.click(desk.icon(desk.t("action.open")));
        QTRY_COMPARE(opened.size(), 1);
        QDesktopServices::unsetUrlHandler("file");
        QCOMPARE(opened[0].toLocalFile(), path);
    }

    // A daemon that takes connections and answers none is not up to date, nor
    // stopped: the window says that it is stuck, and how to start it again.
    void stuckDaemonIsSaid() {
        Desk desk([](FakeDaemon &fake) { world(fake, "healthy/"); });
        QTRY_VERIFY(desk.daemon->online());
        desk.daemon->setPatience(300, 60000);
        for (const char *part : {"GET /status", "GET /folders", "GET /devices"})
            desk.fake.hold(part);
        desk.daemon->refresh();
        QTRY_VERIFY_WITH_TIMEOUT(!desk.daemon->online(), 30000);
        QCOMPARE(desk.window->property("stateText").toString(), desk.t("state.silent"));
        QVERIFY(desk.says(desk.t("state.silent")));
#if defined(Q_OS_MACOS)
        const QString again = "launchctl kickstart";
#else
        const QString again = "restart";
#endif
        QVERIFY(desk.window->findChild<QObject *>("offlineHelp")->property("text").toString().contains(again));

        // It moves again.
        QTRY_COMPARE(desk.fake.waiting(), 0);
        desk.daemon->setPatience(60000, 60000);
        for (const char *part : {"GET /status", "GET /folders", "GET /devices"})
            desk.fake.release(part);
        desk.daemon->refresh();
        QTRY_VERIFY(desk.daemon->online());
        QCOMPARE(desk.window->property("stateText").toString(), desk.t("state.ok"));
    }

    // The daemon knows next to nothing of a folder it could not open.
    void folderWithoutDetails() {
        Desk desk([](FakeDaemon &fake) {
            fake.reply("GET /folders", jsonList(QJsonArray{QJsonObject{{"id", DOCUMENTS}, {"state", "error"},
                {"error", "no such directory"}, {"devices", QJsonValue()}}}));
        });
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("folder", DOCUMENTS);
        desk.choose("device", PHONE);
        desk.choose("pair");
        QCoreApplication::processEvents();
        QVERIFY2(desk.warnings.isEmpty(), qPrintable(desk.warnings.join('\n')));
    }

    // A sheet of which a page is missing restores nothing: what is said is
    // what came out.
    void printedSheetIsToldAsItIs() {
        Desk desk;
        FakePrinter printer;
        desk.engine->rootContext()->setContextProperty("printer", &printer);
        QTRY_VERIFY(desk.daemon->online());
        QJsonObject sheet = QJsonDocument::fromJson(fixture("sheet.json")).object();
        sheet.remove("qr");
        sheet["folders"] = QJsonArray{"Docu\nments", "Photos"};
        sheet["connected"] = QJsonArray{};
        desk.fake.reply("POST /recovery-sheet", json(sheet));
        desk.choose("sheet");
        desk.click(desk.button(desk.t("sheet.create")));
        QTRY_VERIFY(desk.button(desk.t("sheet.print")));
        // Too long for a QR code: that is said, on the paper too. No node was
        // there to hear of the sheet: that is for now only.
        QVERIFY(desk.says(desk.t("sheet.noQr")));
        QVERIFY(desk.says(desk.t("sheet.unreceived")));

        for (const int pages : {3, 1}) {
            printer.pages = pages;
            desk.click(desk.button(desk.t("sheet.print")));
            QVERIFY(desk.says(desk.strings.n("sheet.printed", pages)));
        }
        QVERIFY(printer.lines.contains(desk.t("sheet.noQr")));
        QVERIFY(!printer.lines.contains(desk.t("sheet.unreceived")));
        QVERIFY(printer.lines.contains(desk.t("sheet.folders").arg("Docu ments, Photos")));
        QCOMPARE(printer.text.remove(QRegularExpression("\\s")), sheet["text"].toString());
        QCOMPARE(printer.footer.arg(2).arg(3).section(',', -1).trimmed(), QString("page 2 sur 3."));

        printer.pages = -1;
        desk.click(desk.button(desk.t("sheet.print")));
        QVERIFY(desk.says(desk.t("sheet.printFailed")));
        // Given up in the print dialog: nothing was printed, nothing is said.
        desk.daemon->clearError();
        printer.pages = 0;
        desk.click(desk.button(desk.t("sheet.print")));
        QVERIFY(!desk.says(desk.strings.n("sheet.printed", 0)));
        QVERIFY(desk.daemon->error().isEmpty());
    }

    // The daemon keeps nothing of a sheet, and warns no more once it is made:
    // one that was not printed does not go away without a question, whatever
    // would make it go.
    void unprintedSheetGoesAwayOnlyOnceGivenUp() {
        Desk desk;
        FakePrinter printer;
        desk.engine->rootContext()->setContextProperty("printer", &printer);
        QTRY_VERIFY(desk.daemon->online());
        desk.fake.reply("POST /recovery-sheet", fixture("sheet.json"));
        const auto make = [&] {
            desk.choose("sheet");
            QQuickItem *create = desk.button(desk.t("sheet.create"));
            QTRY_VERIFY(create->isEnabled()); // the window may be reading the daemon
            desk.click(create);
            QTRY_VERIFY(desk.button(desk.t("sheet.print")));
        };
        const auto asked = [&] { return desk.button(desk.t("sheet.leaveButton")) != nullptr; };
        const QList<std::function<void()>> ways{
            [&] { QTest::keyClick(desk.window, Qt::Key_Escape); },
            [&] { desk.choose("folder", DOCUMENTS); },
            [&] { desk.click(desk.button(desk.t("sheet.hide"))); },
            [&] { desk.window->close(); },
            [&] { // Ctrl+Q, and the menu of macOS
                QEvent quit(QEvent::Quit);
                QCoreApplication::sendEvent(qApp, &quit);
            },
        };
        make();
        QVERIFY(!desk.says(desk.t("sheet.unreceived"))); // a node has it
        desk.click(desk.button(desk.t("sheet.print"))); // given up in the print dialog
        for (const auto &leave : ways) {
            leave();
            QTRY_VERIFY(asked());
            desk.click(desk.button(desk.t("pair.cancel")));
            QTRY_VERIFY(!asked());
            QVERIFY(desk.window->isVisible());
            QCOMPARE(desk.view(), QString("sheet"));
            QVERIFY(desk.button(desk.t("sheet.print")));
        }
        ways[1]();
        QTRY_VERIFY(asked());
        desk.click(desk.button(desk.t("sheet.leaveButton")));
        QTRY_COMPARE(desk.view(), QString("folder"));
        QTRY_VERIFY(!asked());

        // Printed, it goes as anything else does.
        make();
        printer.pages = 1;
        desk.click(desk.button(desk.t("sheet.print")));
        ways[0]();
        QTRY_COMPARE(desk.view(), QString());
        QVERIFY(!asked());

        // The window closes once the sheet is given up.
        make();
        ways[3]();
        QTRY_VERIFY(asked());
        desk.click(desk.button(desk.t("sheet.leaveButton")));
        QTRY_VERIFY(!desk.window->isVisible());
    }

    // A sheet that is on its way is as lost as one on show when its view goes:
    // that is asked too, and nobody is told that all is done when it comes
    // after all. The warning that there was none is gone by then: the page of
    // the node leads to another.
    void sheetThatNobodySawIsLost() {
        const QByteArray route = "POST /recovery-sheet";
        Desk desk([](FakeDaemon &fake) { world(fake, "healthy/"); });
        QTRY_VERIFY(desk.daemon->online());
        desk.choose("device", PHONE);
        QVERIFY(!desk.button(desk.t("action.recoverySheet")));
        const auto create = [&] {
            desk.choose("device", NODE);
            QVERIFY(desk.button(desk.t("action.recoverySheet")));
            desk.click(desk.button(desk.t("action.recoverySheet")));
            QTRY_COMPARE(desk.view(), QString("sheet"));
            QTRY_VERIFY(desk.button(desk.t("sheet.create"))->isEnabled());
            desk.click(desk.button(desk.t("sheet.create")));
        };
        // Refused, there is nothing to lose.
        desk.fake.reply(route, json({{"error", "no space left on device"}}), 500);
        create();
        QTRY_VERIFY(desk.says("no space left on device"));
        QTest::keyClick(desk.window, Qt::Key_Escape);
        QTRY_COMPARE(desk.view(), QString());

        desk.fake.reply(route, fixture("sheet.json"));
        desk.fake.hold(route);
        create();
        QTRY_COMPARE(desk.fake.count(route), 2);
        QTest::keyClick(desk.window, Qt::Key_Escape);
        QTRY_VERIFY(desk.button(desk.t("sheet.leaveButton")));
        QCOMPARE(desk.view(), QString("sheet"));
        desk.click(desk.button(desk.t("sheet.leaveButton")));
        QTRY_COMPARE(desk.view(), QString());
        QTRY_VERIFY(!desk.button(desk.t("sheet.leaveButton")));
        desk.fake.release(route);
        const QString lost = QString::fromUtf8("La fiche de secours qui vient d'être créée n'a été vue par personne : elle est perdue.");
        QTRY_VERIFY(!desk.daemon->error().isEmpty() || !desk.daemon->notice().isEmpty());
        QVERIFY(desk.says(lost));
        QCOMPARE(desk.daemon->notice(), QString());
        // It stays until it is read.
        desk.refreshed();
        QVERIFY(desk.says(lost));
        create();
        QTRY_VERIFY(desk.button(desk.t("sheet.print")));
        QVERIFY(!desk.says(lost));
    }

    // What becomes of the encrypted copy without a sheet is said where one is
    // made, and with the warning that none was.
    void sheetSaysWhatIsLostWithoutIt_data() {
        QTest::addColumn<QString>("language");
        QTest::addColumn<QString>("lost");
        QTest::newRow("fr") << "fr" << "pour toujours";
        QTest::newRow("en") << "en" << "for good";
    }
    void sheetSaysWhatIsLostWithoutIt() {
        QFETCH(QString, language);
        QFETCH(QString, lost);
        Desk desk([](FakeDaemon &fake) {
            change(fake, "status", [](QJsonObject &status) {
                status["problems"] = QJsonArray{QJsonObject{{"level", "warning"}, {"kind", "no-recovery-sheet"},
                    {"action", "recovery-sheet"}, {"folder", DOCUMENTS}, {"message", "an untrusted node keeps this folder"}}};
            });
        }, language);
        QTRY_VERIFY(desk.daemon->online());
        QTRY_VERIFY(desk.says(lost));
        change(desk.fake, "status", [](QJsonObject &status) { status["problems"] = QJsonArray(); });
        desk.refreshed();
        QVERIFY(!desk.says(lost));
        desk.choose("sheet");
        QVERIFY(desk.says(lost));
    }

public slots:
    void open(const QUrl &url) { opened << url; }

private:
    static QByteArrayList pairingRequests(const FakeDaemon &fake) {
        QByteArrayList methods;
        for (const FakeDaemon::Hit &hit : fake.hits)
            if (hit.path == "/pairing")
                methods << hit.method;
        return methods;
    }

    QList<QUrl> opened;
};

QObject *windowTests() {
    return new WindowTests;
}

#include "window_tests.moc"
