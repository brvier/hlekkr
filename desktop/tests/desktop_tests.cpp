#include <QDir>
#include <QFile>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLocalServer>
#include <QLocalSocket>
#include <QPainter>
#include <QQmlApplicationEngine>
#include <QQmlError>
#include <QQuickStyle>
#include <QQuickWindow>
#include <QSignalSpy>
#include <QTemporaryDir>
#include <QtTest>

#include "app.h"

// A daemon that answers what a test tells it to, on a local socket like the
// real one, and remembers what it was asked.
class FakeDaemon : public QObject {
public:
    struct Hit {
        QByteArray method, path, body;
    };

    explicit FakeDaemon(const QString &path) {
        connect(&m_server, &QLocalServer::newConnection, this, [this] {
            while (QLocalSocket *socket = m_server.nextPendingConnection()) {
                connect(socket, &QLocalSocket::readyRead, this, [this, socket] { read(socket); });
                connect(socket, &QLocalSocket::disconnected, this, [this, socket] {
                    m_followers.removeAll(socket);
                    m_buffers.remove(socket);
                    socket->deleteLater();
                });
            }
        });
        m_server.listen(path);
    }

    bool listening() const { return m_server.isListening(); }
    bool followed() const { return !m_followers.isEmpty(); }

    // route is "GET /status".
    void reply(const QByteArray &route, const QByteArray &json, int status = 200) { m_replies[route] = {status, json}; }

    int count(const QByteArray &route) const {
        int n = 0;
        for (const Hit &hit : hits)
            if (hit.method + ' ' + hit.path == route)
                n++;
        return n;
    }

    // publish sends an event to whoever follows them.
    void publish(const QByteArray &event) {
        for (QLocalSocket *socket : std::as_const(m_followers)) {
            socket->write(event + "\n");
            socket->flush();
        }
    }

    QList<Hit> hits;

private:
    void read(QLocalSocket *socket) {
        QByteArray &buffer = m_buffers[socket];
        buffer += socket->readAll();
        const qsizetype end = buffer.indexOf("\r\n\r\n");
        if (end < 0)
            return;
        const QList<QByteArray> lines = buffer.left(end).split('\n');
        qsizetype length = 0;
        for (const QByteArray &line : lines)
            if (line.toLower().startsWith("content-length:"))
                length = line.mid(15).trimmed().toLongLong();
        if (buffer.size() < end + 4 + length)
            return;
        const QList<QByteArray> first = lines.value(0).trimmed().split(' ');
        const Hit hit{first.value(0), first.value(1), buffer.mid(end + 4, length)};
        hits.append(hit);
        buffer.clear();

        if (hit.path.startsWith("/events")) {
            socket->write("HTTP/1.0 200 OK\r\nContent-Type: application/x-ndjson\r\n\r\n");
            socket->flush();
            m_followers.append(socket);
            return;
        }
        const auto answer = m_replies.value(hit.method + ' ' + hit.path, {404, "{\"error\":\"introuvable\"}"});
        socket->write("HTTP/1.0 " + QByteArray::number(answer.first) + " -\r\nContent-Type: application/json\r\n\r\n"
                      + answer.second);
        socket->disconnectFromServer();
    }

    QHash<QByteArray, QPair<int, QByteArray>> m_replies;
    QHash<QLocalSocket *, QByteArray> m_buffers;
    QList<QLocalSocket *> m_followers;
    // Last, so that it goes first: closing its connections still reaches the
    // lists above.
    QLocalServer m_server;
};

// Made-up devices and folders (fixtures/): a computer, its phone, a hub and a
// node that is not trusted. They are files rather than text in here: moc
// loses the test class behind raw strings.
static const char PHONE[] = "PHON-E2AA-BBBB-CCCC-DDDD-EEEE-FFFF-GGGG-HHHH-IIII-JJJJ-KKKK-LLLL";

static QByteArray json(const QJsonObject &object) {
    return QJsonDocument(object).toJson(QJsonDocument::Compact);
}

// world gives the fake daemon something to tell. Without a set, the made-up
// group has its troubles (a conflict, altered data, deletions to confirm, an
// offered folder, a paused folder, an absent node): what the tests look at.
// The "healthy/" set is the same group when all is well: what the
// documentation shows.
static void world(FakeDaemon &fake, const char *set = "") {
    for (const char *part : {"status", "folders", "devices"}) {
        QFile file(QStringLiteral(":/fixtures/%1%2.json").arg(QLatin1String(set), QLatin1String(part)));
        const bool opened = file.open(QIODevice::ReadOnly);
        Q_ASSERT(opened);
        fake.reply(QByteArray("GET /") + part, file.readAll());
    }
}

// What the window sees of a Mac (mac.h), on any system.
class FakeMac : public QObject {
    Q_OBJECT
    Q_PROPERTY(QString background MEMBER background NOTIFY backgroundChanged)

public:
    Q_INVOKABLE void enable() { enabled++; }
    Q_INVOKABLE void openSettings() { settings++; }
    Q_INVOKABLE void updated(const QString &version) { running = version; }
    Q_INVOKABLE void showState(const QString &state, const QString &) { shown = state; }
    Q_INVOKABLE void notify(const QString &title, const QString &body) { notices << title + "|" + body; }
    Q_INVOKABLE void windowShown(bool) {}

    QString background = "off", running, shown;
    QStringList notices;
    int enabled = 0, settings = 0;

signals:
    void backgroundChanged();
    void openRequested();
    void failed(const QString &error);
};

class DesktopTests : public QObject {
    Q_OBJECT

private slots:
    void initTestCase() { QQuickStyle::setStyle("Material"); }

    void overviewLoads() {
        QTemporaryDir dir;
        FakeDaemon fake(dir.filePath("api.sock"));
        QVERIFY(fake.listening());
        world(fake);

        Daemon daemon(dir.filePath("api.sock"));
        QVERIFY(!daemon.loaded());
        QTRY_VERIFY(daemon.online());
        QVERIFY(daemon.loaded());
        QCOMPARE(daemon.overview().value("status").toObject().value("name").toString(), QString("bureau"));
        QCOMPARE(daemon.overview().value("folders").toArray().size(), 2);
        QCOMPARE(daemon.overview().value("devices").toArray().size(), 3);
    }

    void offlineWithoutDaemon() {
        QTemporaryDir dir;
        Daemon daemon(dir.filePath("absent.sock"));
        QTRY_VERIFY(daemon.loaded());
        QVERIFY(!daemon.online());
    }

    // A daemon that stops is seen, and what it said before is kept.
    void offlineWhenTheDaemonStops() {
        QTemporaryDir dir;
        auto *fake = new FakeDaemon(dir.filePath("api.sock"));
        world(*fake);
        Daemon daemon(dir.filePath("api.sock"));
        QTRY_VERIFY(daemon.online());
        QTRY_VERIFY(fake->followed());

        delete fake;
        QFile::remove(dir.filePath("api.sock"));
        QTRY_VERIFY(!daemon.online());
        QCOMPARE(daemon.overview().value("folders").toArray().size(), 2);
    }

    void runReportsWhatTheDaemonSays() {
        QTemporaryDir dir;
        FakeDaemon fake(dir.filePath("api.sock"));
        world(fake);
        fake.reply("POST /folders/documents-k3x9a/pause", "{}");
        fake.reply("DELETE /devices/INCONNU", json({{"error", "appareil inconnu"}}), 404);

        Daemon daemon(dir.filePath("api.sock"));
        daemon.setUnreachableText("injoignable");
        QTRY_VERIFY(daemon.online());

        daemon.run("POST", "/folders/documents-k3x9a/pause", QJsonValue(), "Fait");
        QVERIFY(daemon.busy());
        QTRY_COMPARE(daemon.notice(), QString("Fait"));
        QVERIFY(daemon.error().isEmpty());
        QTRY_VERIFY(!daemon.busy());

        daemon.run("DELETE", "/devices/INCONNU", QJsonValue(), "Fait");
        QTRY_COMPARE(daemon.error(), QString("appareil inconnu"));
        daemon.clearError();
        QVERIFY(daemon.error().isEmpty());
    }

    void runSaysWhenTheDaemonIsAway() {
        QTemporaryDir dir;
        Daemon daemon(dir.filePath("absent.sock"));
        daemon.setUnreachableText("injoignable");
        daemon.run("POST", "/folders/x/pause");
        QTRY_COMPARE(daemon.error(), QString("injoignable"));
    }

    void callSendsTheBodyAndGivesTheReply() {
        QTemporaryDir dir;
        FakeDaemon fake(dir.filePath("api.sock"));
        world(fake);
        fake.reply("POST /pairing", json({{"payload", "x:pair?abc"}}));

        Daemon daemon(dir.filePath("api.sock"));
        QTRY_VERIFY(daemon.online());
        QSignalSpy replied(&daemon, &Daemon::replied);
        const int id = daemon.call("POST", "/pairing", QJsonObject{{"trust", "untrusted"}});
        QTRY_COMPARE(replied.count(), 1);
        QCOMPARE(replied.at(0).at(0).toInt(), id);
        QVERIFY(replied.at(0).at(1).toBool());
        QCOMPARE(replied.at(0).at(2).toJsonValue().toObject().value("payload").toString(), QString("x:pair?abc"));

        QByteArray sent;
        for (const FakeDaemon::Hit &hit : std::as_const(fake.hits))
            if (hit.path == "/pairing")
                sent = hit.body;
        QCOMPARE(QJsonDocument::fromJson(sent).object().value("trust").toString(), QString("untrusted"));
    }

    void eventsRefreshTheOverview() {
        QTemporaryDir dir;
        FakeDaemon fake(dir.filePath("api.sock"));
        world(fake);

        Daemon daemon(dir.filePath("api.sock"));
        QSignalSpy events(&daemon, &Daemon::published);
        QTRY_VERIFY(daemon.online());
        QTRY_VERIFY(fake.followed());
        const int before = fake.count("GET /status");

        fake.publish(json({{"id", 1}, {"type", "device-connected"}, {"time", "2026-01-01T10:00:00Z"}}));
        QTRY_COMPARE(events.count(), 1);
        QCOMPARE(events.at(0).at(0).toJsonObject().value("type").toString(), QString("device-connected"));
        QTRY_VERIFY(fake.count("GET /status") > before);
    }

    void stringsSpeakTheLanguageAsked() {
        Catalog fr("fr");
        QCOMPARE(fr.language(), QString("fr"));
        QCOMPARE(fr.t("state.ok"), QString::fromUtf8("À jour"));
        QCOMPARE(fr.t("no.such.key"), QString("no.such.key"));
        QCOMPARE(fr.n("state.problem", 0), QString::fromUtf8("0 problème"));
        QCOMPARE(fr.n("state.problem", 1), QString::fromUtf8("1 problème"));
        QCOMPARE(fr.n("state.problem", 3), QString::fromUtf8("3 problèmes"));

        Catalog en("en");
        QCOMPARE(en.language(), QString("en"));
        QVERIFY(en.t("state.ok") != fr.t("state.ok"));
        QVERIFY(en.n("state.problem", 0) != en.n("state.problem", 1));

        // A language without a catalog reads English.
        QCOMPARE(Catalog("de").language(), QString("en"));
    }

    void stringsFollowTheDesktop() {
        QTemporaryDir dir;
        QFile file(dir.filePath("language"));
        QVERIFY(file.open(QIODevice::WriteOnly));
        file.write("fr\n");
        file.close();

        QCOMPARE(Catalog::pick("", dir.filePath("language"), "en_US"), QString("fr"));
        QCOMPARE(Catalog::pick("en", dir.filePath("language"), "fr_FR"), QString("en"));
        QCOMPARE(Catalog::pick("", dir.filePath("absent"), "fr_CA"), QString("fr"));
        QCOMPARE(Catalog("", ":/i18n", dir.filePath("language")).language(), QString("fr"));
    }

    // The printed sheet: its text at the top, its QR code below, black on a
    // white page, nothing past the page's edges.
    void sheetPage() {
        QFile file(":/fixtures/sheet.json");
        QVERIFY(file.open(QIODevice::ReadOnly));
        const QJsonObject sheet = QJsonDocument::fromJson(file.readAll()).object();
        QStringList rows;
        for (const QJsonValue &row : sheet["qr"].toObject()["rows"].toArray())
            rows << row.toString();
        QVERIFY(rows.size() > 20);

        QImage image(1240, 1754, QImage::Format_RGB32); // A4 at 150 dpi
        image.setDotsPerMeterX(5906);
        image.setDotsPerMeterY(5906);
        image.fill(QColor(128, 128, 128));
        const QRect page = image.rect().adjusted(118, 118, -118, -118);
        QPainter painter(&image);
        Printer::paintSheet(painter, page, "Fiche de secours", {"Créée le 10/12/2026", "Dossiers : Documents"},
                            sheet["text"].toString(), rows);
        painter.end();

        const auto dark = [&](int top, int bottom) {
            int n = 0;
            for (int y = top; y < bottom; y++)
                for (int x = page.left(); x <= page.right(); x++)
                    n += qGray(image.pixel(x, y)) < 96;
            return n;
        };
        QVERIFY(dark(page.top(), page.top() + page.height() / 3) > 1000);
        QVERIFY(dark(page.top() + page.height() / 3, page.bottom()) > 20000);
        QCOMPARE(image.pixel(page.left() + 1, page.bottom() - 1), qRgb(255, 255, 255));
        QCOMPARE(image.pixel(10, 10), qRgb(128, 128, 128));
        for (int y = 0; y < image.height(); y++)
            QCOMPARE(image.pixel(page.right() + 4, y), qRgb(128, 128, 128));
        const QString grabs = qEnvironmentVariable("GRAB_DIR");
        if (!grabs.isEmpty() && QDir().mkpath(grabs))
            QVERIFY(image.save(grabs + "/sheet-page.png"));
    }

    // The application's own texts exist in both languages.
    void catalogsHaveTheSameKeys() {
        auto keys = [](const QString &path) {
            QFile file(path);
            return file.open(QIODevice::ReadOnly) ? QJsonDocument::fromJson(file.readAll()).object().keys() : QStringList();
        };
        QVERIFY(!keys(":/i18n/fr.json").isEmpty());
        QCOMPARE(keys(":/i18n/en.json"), keys(":/i18n/fr.json"));
        QCOMPARE(keys(":/i18n/panel/en.json"), keys(":/i18n/panel/fr.json"));
    }

    void themeFallsBack() {
        QTemporaryDir dir;
        Theme theme(dir.path());
        QCOMPARE(theme.accent(), QString("#fabd2f"));
        QCOMPARE(theme.accentForeground(), QString("black"));
        QCOMPARE(theme.background(), QString("#282828"));
        QVERIFY(theme.dark());
        QCOMPARE(theme.radius(), 8);
    }

    void themeReadsThePalette() {
        QTemporaryDir dir;
        QDir(dir.path()).mkpath("theme");
        QFile colors(dir.path() + "/theme/colors.toml");
        QVERIFY(colors.open(QIODevice::WriteOnly));
        colors.write("mode = \"light\"\n\naccent = \"#112233\"\nbackground = \"#fafafa\"\nforeground = '#202020'\n");
        colors.close();

        Theme theme(dir.path());
        QCOMPARE(theme.accent(), QString("#112233"));
        QCOMPARE(theme.accentForeground(), QString("white"));
        QCOMPARE(theme.background(), QString("#fafafa"));
        QCOMPARE(theme.foreground(), QString("#202020"));
        QVERIFY(!theme.dark());
        // No lighter background named: one is made from the background.
        QVERIFY(theme.surface() != theme.background());
        QCOMPARE(theme.dim(), QString("#ad202020"));
        // A color the theme does not name keeps its default.
        QCOMPARE(theme.red(), QString("#fb4934"));
    }

    void themeFollowsHyprlandRounding() {
        QTemporaryDir dir;
        const QString response = dir.filePath("response.json"), command = dir.filePath("hyprctl");
        auto write = [](const QString &path, const QByteArray &data) {
            QFile file(path);
            return file.open(QIODevice::WriteOnly) && file.write(data) == data.size();
        };
        QVERIFY(write(command, "#!/bin/sh\ncat '" + response.toUtf8() + "'\n"));
        QVERIFY(QFile::setPermissions(command, QFile::ReadOwner | QFile::WriteOwner | QFile::ExeOwner));
        QVERIFY(write(response, "{\"int\":0}"));

        Theme theme(dir.path(), nullptr, command);
        QCOMPARE(theme.radius(), 0);
        QVERIFY(write(response, "{\"int\":6}"));
        QTRY_COMPARE(theme.radius(), 6);
    }

    // The window loads and shows each of its views without a warning, first
    // when all is well, then with the troubles of the made-up group. With
    // GRAB_DIR set, a picture of each is saved there; the documentation uses
    // those of the first part.
    void windowShowsEachView() {
        QTemporaryDir dir;
        FakeDaemon fake(dir.filePath("api.sock"));
        world(fake, "healthy/");
        Catalog strings("fr");
        Theme theme(dir.path());
        Daemon daemon(dir.filePath("api.sock"));

        QQmlApplicationEngine engine;
        QStringList warnings;
        connect(&engine, &QQmlEngine::warnings, this, [&warnings](const QList<QQmlError> &list) {
            for (const QQmlError &warning : list)
                warnings << warning.toString();
        });
        exposeToQml(engine, &daemon, &strings, &theme);
        engine.load(QUrl("qrc:/Main.qml"));
        QCOMPARE(engine.rootObjects().size(), 1);
        auto *window = qobject_cast<QQuickWindow *>(engine.rootObjects().constFirst());
        QVERIFY(window);
        QTRY_VERIFY(daemon.online());

        const QString grabs = qEnvironmentVariable("GRAB_DIR");
        if (!grabs.isEmpty())
            QVERIFY(QDir().mkpath(grabs));
        auto show = [&](const QString &view, const QString &id, const QString &file) {
            QVERIFY(QMetaObject::invokeMethod(window, "choose", Q_ARG(QVariant, view), Q_ARG(QVariant, id)));
            QTest::qWait(250);
            QCOMPARE(window->property("view").toString(), view);
            if (!grabs.isEmpty())
                QVERIFY(window->grabWindow().save(grabs + "/" + file + ".png"));
        };
        QTRY_COMPARE(window->property("syncState").toString(), QString("ok"));
        show("", "", "overview");
        show("folder", "documents-k3x9a", "folder");
        show("device", PHONE, "device");
        show("new-folder", "", "new-folder");
        show("pair", "", "pair");

        // Ask for a code: the view shows what the daemon answers. The matrix
        // is a real QR code of a made-up string, as the daemon would draw it.
        QFile offered(":/fixtures/pairing.json");
        QVERIFY(offered.open(QIODevice::ReadOnly));
        QJsonObject offer = QJsonDocument::fromJson(offered.readAll()).object();
        QVERIFY(!offer.isEmpty());
        offer["expires"] = QDateTime::currentDateTimeUtc().addSecs(300).toString(Qt::ISODate);
        fake.reply("POST /pairing", json(offer));
        QObject *pair = window->findChild<QObject *>("pairView");
        QVERIFY(pair);
        QVERIFY(QMetaObject::invokeMethod(pair, "show"));
        QTRY_VERIFY(!pair->property("offer").isNull());
        QTRY_VERIFY(pair->property("remaining").toInt() > 200);
        QTest::qWait(100);
        if (!grabs.isEmpty())
            QVERIFY(window->grabWindow().save(grabs + "/pair-code.png"));
        // Leaving the view cancels the code.
        show("", "", "overview");
        QTRY_COMPARE(fake.count("DELETE /pairing"), 1);

        // The recovery sheet: created only when asked, then shown to be
        // printed; leaving the view forgets it.
        QFile sheetFile(":/fixtures/sheet.json");
        QVERIFY(sheetFile.open(QIODevice::ReadOnly));
        const QByteArray sheetJson = sheetFile.readAll();
        const QString body = QJsonDocument::fromJson(sheetJson).object()["text"].toString().section(':', 1);
        fake.reply("POST /recovery-sheet", sheetJson);
        show("sheet", "", "sheet");
        QCOMPARE(fake.count("POST /recovery-sheet"), 0);
        QObject *sheetView = window->findChild<QObject *>("sheetView");
        QVERIFY(sheetView);
        QVERIFY(QMetaObject::invokeMethod(sheetView, "create"));
        QTRY_VERIFY(!sheetView->property("sheet").isNull());
        QCOMPARE(fake.count("POST /recovery-sheet"), 1);
        QObject *sheetText = window->findChild<QObject *>("sheetText");
        QVERIFY(sheetText);
        QVERIFY2(sheetText->property("text").toString().contains(body.left(6) + " " + body.mid(6, 6)),
                 qPrintable(sheetText->property("text").toString()));
        QTest::qWait(100);
        if (!grabs.isEmpty())
            QVERIFY(window->grabWindow().save(grabs + "/sheet-shown.png"));
        show("", "", "overview");
        QVERIFY(!window->findChild<QObject *>("sheetText"));

        // The same group with its troubles.
        world(fake);
        daemon.refresh();
        QTRY_COMPARE(window->property("syncState").toString(), QString("problem"));
        show("", "", "problems");
        show("folder", "documents-k3x9a", "problems-folder");
        show("offered", "photos-7hq2m", "offered");
        show("folder", "no-such-folder", "gone");

        // The daemon stops answering: the window says how the system at
        // hand starts it.
        for (const char *part : {"GET /status", "GET /folders", "GET /devices"})
            fake.reply(part, "{}", 500);
        daemon.refresh();
        QTRY_COMPARE(window->property("syncState").toString(), QString("offline"));
        show("", "", "offline");
        QObject *help = window->findChild<QObject *>("offlineHelp");
        QVERIFY(help);
        const QString command = help->property("text").toString();
#if defined(Q_OS_MACOS)
        QVERIFY2(command.contains("launchctl bootstrap") && command.contains(BRAND_NAME "d.plist"), qPrintable(command));
#else
        QVERIFY2(command.contains("systemctl --user") && command.contains(BRAND_NAME "d"), qPrintable(command));
#endif
        QVERIFY2(warnings.isEmpty(), qPrintable(warnings.join("\n")));
    }

    // On a Mac: the window waits to be asked for, offers to start the daemon
    // that the application carries, and tells the problems while it is not
    // looked at.
    void windowOnAMac() {
        QTemporaryDir dir;
        FakeDaemon fake(dir.filePath("api.sock"));
        Catalog strings("fr");
        Theme theme(dir.path());
        Daemon daemon(dir.filePath("api.sock"));
        FakeMac mac;

        QQmlApplicationEngine engine;
        QStringList warnings;
        connect(&engine, &QQmlEngine::warnings, this, [&warnings](const QList<QQmlError> &list) {
            for (const QQmlError &warning : list)
                warnings << warning.toString();
        });
        exposeToQml(engine, &daemon, &strings, &theme, {}, &mac);
        engine.load(QUrl("qrc:/Main.qml"));
        QCOMPARE(engine.rootObjects().size(), 1);
        auto *window = qobject_cast<QQuickWindow *>(engine.rootObjects().constFirst());
        QVERIFY(window);
        QTRY_VERIFY(daemon.loaded());
        QVERIFY(!window->isVisible());
        QCOMPARE(mac.shown, QString("offline"));

        emit mac.openRequested();
        QTRY_VERIFY(window->isVisible());
        QObject *help = window->findChild<QObject *>("offlineHelp"), *start = window->findChild<QObject *>("startDaemon");
        QVERIFY(help && start);
        const QString grabs = qEnvironmentVariable("GRAB_DIR");
        for (const char *background : {"off", "approval", "on", "misplaced"}) {
            mac.background = background;
            emit mac.backgroundChanged();
            const bool asks = mac.background == "off" || mac.background == "approval";
            QCOMPARE(start->property("visible").toBool(), asks);
            const QString text = help->property("text").toString();
            QVERIFY2(!text.contains("mac.") && !text.contains("%1") && !text.contains("launchctl"), qPrintable(text));
            QTest::qWait(100);
            if (!grabs.isEmpty() && QDir().mkpath(grabs))
                QVERIFY(window->grabWindow().save(grabs + "/mac-" + background + ".png"));
            if (asks)
                QVERIFY(QMetaObject::invokeMethod(start, "clicked"));
        }
        QCOMPARE(mac.enabled, 1);
        QCOMPARE(mac.settings, 1);

        // The daemon answers, with problems: told once they have lasted, and
        // in one word when there are many.
        window->hide();
        world(fake);
        daemon.refresh();
        QTRY_COMPARE(mac.shown, QString("problem"));
        QVERIFY(!mac.running.isEmpty());
        QVERIFY(mac.notices.isEmpty());
        QTRY_VERIFY_WITH_TIMEOUT(!mac.notices.isEmpty(), 8000);
        const int problems = daemon.overview().value("status").toObject().value("problems").toArray().size();
        QCOMPARE(mac.notices.size(), problems > 3 ? 1 : problems);
        QVERIFY2(!mac.notices.join("").contains("%1"), qPrintable(mac.notices.join("\n")));
        QVERIFY2(warnings.isEmpty(), qPrintable(warnings.join("\n")));
    }
};

QTEST_MAIN(DesktopTests)
#include "desktop_tests.moc"
