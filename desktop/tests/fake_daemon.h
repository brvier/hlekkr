#pragma once

#include <QDateTime>
#include <QFile>
#include <QHash>
#include <QJsonArray>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLocalServer>
#include <QLocalSocket>
#include <QObject>
#include <QSet>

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
                    m_waiting.removeIf([socket](const Waiting &waiting) { return waiting.socket == socket; });
                    m_buffers.remove(socket);
                    socket->deleteLater();
                });
            }
        });
        m_server.listen(path);
    }

    bool listening() const { return m_server.isListening(); }
    bool followed() const { return !m_followers.isEmpty(); }

    // route is "GET /status". A status of 0 closes the connection without an
    // answer.
    void reply(const QByteArray &route, const QByteArray &json, int status = 200) { m_replies[route] = {status, json}; }
    // said is what a route answers.
    QByteArray said(const QByteArray &route) const { return m_replies.value(route).second; }

    // hold keeps a route without an answer, until release gives it. waiting
    // is how many of its requests are still connected.
    void hold(const QByteArray &route) { m_held.insert(route); }
    void release(const QByteArray &route) {
        m_held.remove(route);
        const QList<Waiting> waiting = m_waiting;
        m_waiting.removeIf([&route](const Waiting &one) { return one.route == route; });
        for (const Waiting &one : waiting)
            if (one.route == route)
                answer(one.socket, route);
    }

    qsizetype waiting() const { return m_waiting.size(); }

    int count(const QByteArray &route) const {
        int n = 0;
        for (const Hit &hit : hits)
            if (hit.method + ' ' + hit.path == route)
                n++;
        return n;
    }

    // body is what came with the last request to a route.
    QJsonObject body(const QByteArray &route) const {
        QByteArray body;
        for (const Hit &hit : hits)
            if (hit.method + ' ' + hit.path == route)
                body = hit.body;
        return QJsonDocument::fromJson(body).object();
    }

    // publish sends an event to whoever follows them.
    void publish(const QByteArray &event) {
        for (QLocalSocket *socket : std::as_const(m_followers)) {
            socket->write(event + "\n");
            socket->flush();
        }
    }

    // hangUp ends the events without a word more, as when a daemon that goes on
    // is no longer read.
    void hangUp() {
        const QList<QLocalSocket *> followers = m_followers;
        for (QLocalSocket *socket : followers)
            socket->disconnectFromServer();
    }

    // startedAt changes when it says it has started.
    void startedAt(const QDateTime &time) {
        QJsonObject status = QJsonDocument::fromJson(said("GET /status")).object();
        status["started"] = time.toString(Qt::ISODateWithMs);
        reply("GET /status", QJsonDocument(status).toJson());
    }

    QList<Hit> hits;

private:
    struct Waiting {
        QLocalSocket *socket;
        QByteArray route;
    };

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

        const QByteArray route = hit.method + ' ' + hit.path;
        if (m_held.contains(route)) {
            m_waiting.append({socket, route});
            return;
        }
        if (hit.path.startsWith("/events")) {
            socket->write("HTTP/1.0 200 OK\r\nContent-Type: application/x-ndjson\r\n\r\n");
            socket->flush();
            m_followers.append(socket);
            return;
        }
        answer(socket, route);
    }

    void answer(QLocalSocket *socket, const QByteArray &route) {
        const auto answer = m_replies.value(route, {404, "{\"error\":\"introuvable\"}"});
        if (answer.first != 0)
            socket->write("HTTP/1.0 " + QByteArray::number(answer.first) + " -\r\nContent-Type: application/json\r\n\r\n"
                          + answer.second);
        socket->disconnectFromServer();
    }

    QHash<QByteArray, QPair<int, QByteArray>> m_replies;
    QSet<QByteArray> m_held;
    QList<Waiting> m_waiting;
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

inline QByteArray json(const QJsonObject &object) {
    return QJsonDocument(object).toJson(QJsonDocument::Compact);
}

inline QByteArray jsonList(const QJsonArray &array) {
    return QJsonDocument(array).toJson(QJsonDocument::Compact);
}

inline QByteArray fixture(const QString &name) {
    QFile file(":/fixtures/" + name);
    const bool opened = file.open(QIODevice::ReadOnly);
    Q_ASSERT(opened);
    return file.readAll();
}

// world gives the fake daemon something to tell. Without a set, the made-up
// group has its troubles (a conflict, altered data, deletions to confirm, an
// offered folder, a paused folder, an absent node): what the tests look at.
// The "healthy/" set is the same group when all is well: what the
// documentation shows.
inline void world(FakeDaemon &fake, const char *set = "") {
    for (const char *part : {"status", "folders", "devices"})
        fake.reply(QByteArray("GET /") + part, fixture(QLatin1String(set) + QLatin1String(part) + ".json"));
}
