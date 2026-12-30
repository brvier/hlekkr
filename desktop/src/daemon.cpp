#include "daemon.h"

#include <QDir>
#include <QEventLoop>
#include <QJsonArray>
#include <QJsonDocument>

// The flow of events says something every 30 s, if only an empty line.
static const int eventsPatience = 90000;

Request::Request(const QString &socket, const QByteArray &method, const QString &path, const QByteArray &body,
                 int patience, bool stream, QObject *parent)
    : QObject(parent), m_stream(stream) {
    m_out = method + ' ' + path.toUtf8() + " HTTP/1.0\r\n";
    if (!body.isEmpty())
        m_out += "Content-Type: application/json\r\nContent-Length: " + QByteArray::number(body.size()) + "\r\n";
    m_out += "\r\n" + body;

    connect(&m_socket, &QLocalSocket::connected, this, [this] {
        m_status = Cut;
        m_socket.write(m_out);
    });
    connect(&m_socket, &QLocalSocket::readyRead, this, &Request::read);
    connect(&m_socket, &QLocalSocket::disconnected, this, [this] { done(m_status); });
    connect(&m_socket, &QLocalSocket::errorOccurred, this, [this](QLocalSocket::LocalSocketError error) {
        // The daemon closing the connection is how every reply ends.
        if (error != QLocalSocket::PeerClosedError)
            done(m_status);
    });
    // A stuck daemon still has its connections accepted, by the system.
    m_patience.setSingleShot(true);
    connect(&m_patience, &QTimer::timeout, this, [this] { done(Silent); });
    m_patience.start(patience);
    // Not from the constructor: a missing socket fails at once, before the
    // caller could connect to finished().
    QTimer::singleShot(0, this, [this, socket] { m_socket.connectToServer(socket); });
}

// The socket says once more that it is disconnected when it is destroyed:
// not to a request that is already half gone.
Request::~Request() {
    m_socket.disconnect(this);
}

void Request::read() {
    m_patience.start();
    m_in += m_socket.readAll();
    if (!m_head) {
        const qsizetype end = m_in.indexOf("\r\n\r\n");
        if (end < 0)
            return;
        // "HTTP/1.0 200 OK"
        const int status = m_in.left(m_in.indexOf("\r\n")).split(' ').value(1).toInt();
        if (status > 0)
            m_status = status;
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

void Request::done(int status) {
    if (m_done)
        return;
    m_done = true;
    // What came with the end of the connection, if it ever opened.
    if (status != Silent && m_socket.isOpen() && m_socket.bytesAvailable() > 0) {
        read();
        status = m_status;
    }
    m_patience.stop();
    emit finished(status, m_stream ? QByteArray() : m_in);
    deleteLater();
}

Daemon::Daemon(const QString &socket, QObject *parent)
    : QObject(parent), m_socket(socket.isEmpty() ? defaultSocket() : socket) {
    m_debounce.setSingleShot(true);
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
    if (directory.isEmpty()) {
        // As the daemon does (core/config): never use a shared temporary
        // directory, which another local user could pre-create.
        QString state = qEnvironmentVariable("XDG_STATE_HOME");
        if (!QDir::isAbsolutePath(state))
            state = QDir::homePath() + "/.local/state";
        directory = state + "/" BRAND_NAME;
    }
    return directory + "/" BRAND_NAME ".sock";
}

Request *Daemon::send(const QByteArray &method, const QString &path, const QByteArray &body, int patience,
                      bool stream) {
    return new Request(m_socket, method, path, body, patience, stream, this);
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
    m_asked++;
    m_failed = m_unanswered = false;
    m_next = {};
    m_pending = 3;
    for (const char *part : {"status", "folders", "devices"}) {
        Request *request = send("GET", QLatin1Char('/') + QLatin1String(part), {}, m_readPatience);
        connect(request, &Request::finished, this, [this, key = QString::fromLatin1(part)](int status, const QByteArray &body) {
            const QJsonDocument reply = QJsonDocument::fromJson(body);
            if (status == Request::Silent)
                m_unanswered = true;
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
    m_read = m_asked;
    m_sinceRead.start();
    const bool online = !m_failed;
    // The last overview is kept while the daemon is away: online says
    // whether it is current.
    if (online != m_online || m_unanswered != m_silent || !m_loaded || (online && m_next != m_overview)) {
        m_online = online;
        m_silent = m_unanswered;
        m_loaded = true;
        if (online) {
            forgetCode();
            m_overview = m_next;
        }
        emit changed();
    }
    if (online && !m_events)
        follow();
    schedule();
    settle();
    if (m_again) {
        m_again = false;
        refresh();
    }
}

// The events of the daemon, for as long as it runs. It stops with the daemon;
// the next refresh that succeeds starts it again.
void Daemon::follow() {
    m_events = send("GET", "/events?since=0&follow=1", {}, eventsPatience, true);
    connect(m_events, &Request::line, this, [this](const QByteArray &line) {
        const QJsonObject event = QJsonDocument::fromJson(line).object();
        if (event.isEmpty())
            return;
        // The device that has the code is in: the code is spent.
        if (event.value("type").toString() == "device-paired" && !m_code.isEmpty()
            && QDateTime::fromString(event.value("time").toString(), Qt::ISODateWithMs) >= m_codeSince) {
            m_codeEnd = {};
            setCode({});
            emit codeUsed(event.value("name").toString());
        }
        emit published(event);
        soon();
    });
    connect(m_events, &Request::finished, this, [this] {
        m_events = nullptr;
        soon();
    });
}

// soon is for an event, which may change the overview: one refresh for all
// those of a moment, and no more than one a second. A long transfer sends
// them without a pause: waiting for one would be waiting for its end.
void Daemon::soon() {
    if (!m_debounce.isActive())
        m_debounce.start(m_sinceRead.isValid() ? int(qMax(300, 1000 - m_sinceRead.elapsed())) : 300);
}

// The events say when something changes; the timer is for what they do not
// say: a transfer's progress while someone looks, and a daemon that comes
// back.
void Daemon::schedule() {
    const bool moving = m_overview.value("status").toObject().value("state").toString() == "syncing";
    m_poll.start(!m_online ? 5000 : m_watching && moving ? 2000 : 30000);
}

int Daemon::call(const QString &method, const QString &path, const QJsonValue &body) {
    setNotice({});
    setError({});
    return start(method, path, body);
}

int Daemon::start(const QString &method, const QString &path, const QJsonValue &body) {
    const int id = ++m_lastCall;
    const QByteArray payload = body.isObject() ? QJsonDocument(body.toObject()).toJson(QJsonDocument::Compact) : QByteArray();
    Request *request = send(method.toUtf8(), path, payload, m_actionPatience);
    m_calls++;
    settle();
    connect(request, &Request::finished, this, [this, id](int status, const QByteArray &body) {
        const QJsonDocument reply = QJsonDocument::fromJson(body);
        const bool ok = status >= 200 && status < 300, away = status == Request::Unreachable;
        QString error;
        if (!ok) {
            error = reply.object().value("error").toString();
            if (error.isEmpty())
                error = away ? m_unreachable : m_stuck;
        }
        // The overview read so far may be from before this action.
        m_calls--;
        m_awaited = m_asked + 1;
        refresh();
        if (id == m_codeCall)
            codeReplied(ok, reply.object(), error, away);
        if (m_runs.contains(id)) {
            const QJsonObject words = m_runs.take(id);
            const QString lost = words.value("lost").toString();
            if (!ok)
                setError(failure(words, error, away));
            else if (!lost.isEmpty())
                setError(lost);
            else
                setNotice(words.value("done").toString());
        }
        emit replied(id, ok, reply.isArray() ? QJsonValue(reply.array()) : QJsonValue(reply.object()), error);
    });
    return id;
}

void Daemon::run(const QString &method, const QString &path, const QJsonValue &body, const QJsonObject &words) {
    announce(call(method, path, body), words);
}

// failure is what is said of an action that failed. away: the daemon was not
// there, so nothing was done.
QString Daemon::failure(const QJsonObject &words, const QString &error, bool away) const {
    const QString undone = away ? words.value("undone").toString() : QString();
    return m_failure.arg(undone.isEmpty() ? words.value("name").toString() : undone, error);
}

void Daemon::settle() {
    const bool busy = m_calls > 0 || m_read < m_awaited;
    if (busy == m_busy)
        return;
    m_busy = busy;
    emit busyChanged();
}

void Daemon::finish(int ms) {
    dropCode();
    if (m_calls == 0)
        return;
    QEventLoop loop;
    connect(this, &Daemon::replied, &loop, [this, &loop] {
        if (m_calls == 0)
            loop.quit();
    });
    QTimer::singleShot(ms, &loop, &QEventLoop::quit);
    loop.exec();
}

void Daemon::showCode(const QJsonValue &grant) {
    setNotice({});
    setError({});
    m_codeWish = Wish::New;
    m_codeGrant = grant;
    nextCode();
}

void Daemon::dropCode() {
    m_codeWish = Wish::None;
    nextCode();
}

// nextCode takes the next step towards the code the window wants, one
// request at a time. A code that was given is cancelled before anything else,
// unless it has expired: the cancellation reaches every code of the daemon,
// those another program shows too.
void Daemon::nextCode() {
    if (m_codeCall != 0 || m_codeWish == Wish::Shown)
        return;
    setCode({});
    m_cancelling = m_codeEnd > QDateTime::currentDateTimeUtc();
    if (m_cancelling) {
        m_codeCall = start("DELETE", "/pairing");
    } else if (m_codeWish == Wish::New) {
        m_codeWish = Wish::Shown;
        m_codeCall = start("POST", "/pairing", m_codeGrant);
    }
}

void Daemon::codeReplied(bool ok, const QJsonObject &reply, const QString &error, bool away) {
    m_codeCall = 0;
    // A daemon that is not there has no code to cancel: it only keeps them in
    // its memory.
    if (!ok && !(m_cancelling && away)) {
        // A code that could not be cancelled is again the next time.
        m_codeWish = Wish::None;
        setError(failure({{"name", m_cancelling ? m_cancelName : m_showName}}, error, away));
        return;
    }
    m_codeSince = QDateTime::currentDateTimeUtc();
    m_codeEnd = QDateTime::fromString(reply.value("expires").toString(), Qt::ISODateWithMs);
    if (m_codeWish == Wish::Shown)
        setCode(reply);
    nextCode();
}

// forgetCode compares the overview that has just been read with the one before:
// a daemon that has started again since it gave a code, which it only keeps in
// its memory, does not know it any more. The end of its events says less: it
// may go on, and a code that is still good must not go out of sight. The date
// alone would not do either: a clock that was set back makes a daemon that has
// not moved look younger than it is.
void Daemon::forgetCode() {
    const auto started = [](const QJsonObject &overview) {
        return QDateTime::fromString(overview.value("status").toObject().value("started").toString(), Qt::ISODateWithMs);
    };
    const QDateTime before = started(m_overview), now = started(m_next);
    if (m_codeEnd <= QDateTime::currentDateTimeUtc() || now == before || now <= m_codeSince)
        return;
    m_codeEnd = {};
    if (m_code.isEmpty())
        return;
    setCode({});
    emit codeLost();
}

void Daemon::setCode(const QJsonObject &code) {
    if (code == m_code)
        return;
    m_code = code;
    emit codeChanged();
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
    if (!error.isEmpty())
        setNotice({});
    if (error == m_error)
        return;
    m_error = error;
    emit errorChanged();
}
