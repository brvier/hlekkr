#include "daemon.h"

#include <QDir>
#include <QJsonArray>
#include <QJsonDocument>

#ifdef Q_OS_UNIX
#include <unistd.h>
#endif

Request::Request(const QString &socket, const QByteArray &method, const QString &path, const QByteArray &body,
                 bool stream, QObject *parent)
    : QObject(parent), m_stream(stream) {
    m_out = method + ' ' + path.toUtf8() + " HTTP/1.0\r\n";
    if (!body.isEmpty())
        m_out += "Content-Type: application/json\r\nContent-Length: " + QByteArray::number(body.size()) + "\r\n";
    m_out += "\r\n" + body;

    connect(&m_socket, &QLocalSocket::connected, this, [this] { m_socket.write(m_out); });
    connect(&m_socket, &QLocalSocket::readyRead, this, &Request::read);
    connect(&m_socket, &QLocalSocket::disconnected, this, &Request::done);
    connect(&m_socket, &QLocalSocket::errorOccurred, this, [this](QLocalSocket::LocalSocketError error) {
        // The daemon closing the connection is how every reply ends.
        if (error != QLocalSocket::PeerClosedError)
            done();
    });
    // Not from the constructor: a missing socket fails at once, before the
    // caller could connect to finished().
    QTimer::singleShot(0, this, [this, socket] { m_socket.connectToServer(socket); });
}

void Request::read() {
    m_in += m_socket.readAll();
    if (!m_head) {
        const qsizetype end = m_in.indexOf("\r\n\r\n");
        if (end < 0)
            return;
        // "HTTP/1.0 200 OK"
        const QList<QByteArray> first = m_in.left(m_in.indexOf("\r\n")).split(' ');
        m_status = first.size() > 1 ? first.at(1).toInt() : 0;
        m_head = true;
        m_in.remove(0, end + 4);
    }
    if (!m_stream)
        return;
    qsizetype newline;
    while ((newline = m_in.indexOf('\n')) >= 0) {
        const QByteArray text = m_in.left(newline).trimmed();
        m_in.remove(0, newline + 1);
        if (!text.isEmpty())
            emit line(text);
    }
}

void Request::done() {
    if (m_done)
        return;
    m_done = true;
    // What came with the end of the connection, if it ever opened.
    if (m_socket.isOpen() && m_socket.bytesAvailable() > 0)
        read();
    emit finished(m_head ? m_status : 0, m_stream ? QByteArray() : m_in);
    deleteLater();
}

Daemon::Daemon(const QString &socket, QObject *parent)
    : QObject(parent), m_socket(socket.isEmpty() ? defaultSocket() : socket) {
    // Every event may change the overview: one refresh per burst.
    m_debounce.setSingleShot(true);
    m_debounce.setInterval(300);
    connect(&m_debounce, &QTimer::timeout, this, &Daemon::refresh);
    connect(&m_poll, &QTimer::timeout, this, &Daemon::refresh);
    m_noticeTimer.setSingleShot(true);
    m_noticeTimer.setInterval(2500);
    connect(&m_noticeTimer, &QTimer::timeout, this, [this] { setNotice({}); });
    schedule();
    refresh();
}

QString Daemon::defaultSocket() {
    QString directory = qEnvironmentVariable("XDG_RUNTIME_DIR");
#if defined(Q_OS_MACOS)
    // As the daemon does (core/config): macOS has no runtime directory and
    // clears its temporary ones, so the socket is in the state directory.
    if (directory.isEmpty()) {
        QString state = qEnvironmentVariable("XDG_STATE_HOME");
        if (!QDir::isAbsolutePath(state))
            state = QDir::homePath() + "/.local/state";
        directory = state + "/" BRAND_NAME;
    }
#elif defined(Q_OS_UNIX)
    if (directory.isEmpty())
        directory = QDir::tempPath() + "/" BRAND_NAME "-" + QString::number(getuid());
#endif
    return directory + "/" BRAND_NAME ".sock";
}

Request *Daemon::send(const QByteArray &method, const QString &path, const QByteArray &body, bool stream) {
    return new Request(m_socket, method, path, body, stream, this);
}

void Daemon::setWatching(bool watching) {
    if (watching == m_watching)
        return;
    m_watching = watching;
    emit watchingChanged();
    schedule();
    if (watching)
        refresh();
}

void Daemon::refresh() {
    if (m_refreshing) {
        m_again = true;
        return;
    }
    m_refreshing = true;
    m_failed = false;
    m_next = {};
    m_pending = 3;
    for (const char *part : {"status", "folders", "devices"}) {
        Request *request = send("GET", QLatin1Char('/') + QLatin1String(part));
        connect(request, &Request::finished, this, [this, key = QString::fromLatin1(part)](int status, const QByteArray &body) {
            const QJsonDocument reply = QJsonDocument::fromJson(body);
            if (status != 200 || reply.isNull())
                m_failed = true;
            else
                m_next.insert(key, reply.isArray() ? QJsonValue(reply.array()) : QJsonValue(reply.object()));
            if (--m_pending == 0)
                refreshed();
        });
    }
}

void Daemon::refreshed() {
    m_refreshing = false;
    const bool online = !m_failed;
    // The last overview is kept while the daemon is away: online says
    // whether it is current.
    if (online != m_online || !m_loaded || (online && m_next != m_overview)) {
        m_online = online;
        m_loaded = true;
        if (online)
            m_overview = m_next;
        emit changed();
    }
    if (online && !m_events)
        follow();
    schedule();
    if (m_again) {
        m_again = false;
        refresh();
    }
}

// The events of the daemon, for as long as it runs. It stops with the daemon;
// the next refresh that succeeds starts it again.
void Daemon::follow() {
    m_events = send("GET", "/events?since=0&follow=1", {}, true);
    connect(m_events, &Request::line, this, [this](const QByteArray &line) {
        const QJsonObject event = QJsonDocument::fromJson(line).object();
        if (event.isEmpty())
            return;
        emit published(event);
        m_debounce.start();
    });
    connect(m_events, &Request::finished, this, [this] {
        m_events = nullptr;
        m_debounce.start();
    });
}

// The events say when something changes; the timer is for what they do not
// say: a transfer's progress while someone looks, and a daemon that comes
// back.
void Daemon::schedule() {
    const bool moving = m_overview.value("status").toObject().value("state").toString() == "syncing";
    m_poll.start(!m_online ? 5000 : m_watching && moving ? 2000 : 30000);
}

int Daemon::call(const QString &method, const QString &path, const QJsonValue &body) {
    const int id = ++m_lastCall;
    const QByteArray payload = body.isObject() ? QJsonDocument(body.toObject()).toJson(QJsonDocument::Compact) : QByteArray();
    Request *request = send(method.toUtf8(), path, payload);
    if (++m_busy == 1)
        emit busyChanged();
    connect(request, &Request::finished, this, [this, id](int status, const QByteArray &body) {
        if (--m_busy == 0)
            emit busyChanged();
        const QJsonDocument reply = QJsonDocument::fromJson(body);
        const bool ok = status >= 200 && status < 300;
        const QString error = ok ? QString() : reply.object().value("error").toString();
        if (m_runs.contains(id)) {
            const QString done = m_runs.take(id);
            if (ok)
                setNotice(done);
            else
                setError(error.isEmpty() ? m_unreachable : error);
        }
        emit replied(id, ok, reply.isArray() ? QJsonValue(reply.array()) : QJsonValue(reply.object()), error);
        refresh();
    });
    return id;
}

void Daemon::run(const QString &method, const QString &path, const QJsonValue &body, const QString &done) {
    setError({});
    m_runs.insert(call(method, path, body), done);
}

void Daemon::setNotice(const QString &notice) {
    if (!notice.isEmpty())
        m_noticeTimer.start();
    if (notice == m_notice)
        return;
    m_notice = notice;
    emit noticeChanged();
}

void Daemon::setError(const QString &error) {
    if (error == m_error)
        return;
    m_error = error;
    emit errorChanged();
}
