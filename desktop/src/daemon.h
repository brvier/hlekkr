#pragma once

#include <QHash>
#include <QJsonObject>
#include <QJsonValue>
#include <QLocalSocket>
#include <QObject>
#include <QTimer>

// One request to the daemon's local API (docs/API.md): HTTP on its local
// socket, one connection per request. It speaks HTTP/1.0 so that a reply
// ends when the daemon closes the connection and is never chunked.
class Request : public QObject {
    Q_OBJECT

public:
    // stream: the body is a flow of lines (the events), handed over one by
    // one instead of kept.
    Request(const QString &socket, const QByteArray &method, const QString &path, const QByteArray &body,
            bool stream, QObject *parent);

signals:
    void line(const QByteArray &line);
    // status is 0 when the daemon could not be reached or did not answer.
    void finished(int status, const QByteArray &body);

private:
    void read();
    void done();

    QLocalSocket m_socket;
    QByteArray m_out, m_in;
    bool m_stream;
    bool m_head = false, m_done = false;
    int m_status = 0;
};

// The daemon as the window sees it: what it knows (the overview), whether it
// answers, and the requests that change something. It talks to the local API
// itself, so the application needs no other program than the daemon.
class Daemon : public QObject {
    Q_OBJECT
    Q_PROPERTY(bool online READ online NOTIFY changed)
    Q_PROPERTY(bool loaded READ loaded NOTIFY changed)
    Q_PROPERTY(QJsonObject overview READ overview NOTIFY changed)
    Q_PROPERTY(bool busy READ busy NOTIFY busyChanged)
    Q_PROPERTY(QString notice READ notice NOTIFY noticeChanged)
    Q_PROPERTY(QString error READ error NOTIFY errorChanged)
    Q_PROPERTY(bool watching READ watching WRITE setWatching NOTIFY watchingChanged)

public:
    explicit Daemon(const QString &socket = {}, QObject *parent = nullptr);

    // Where the daemon listens when nothing else is said (core/config).
    static QString defaultSocket();

    bool online() const { return m_online; }
    bool loaded() const { return m_loaded; }
    // { status, folders, devices }: GET /status, /folders and /devices.
    QJsonObject overview() const { return m_overview; }
    bool busy() const { return m_busy > 0; }
    QString notice() const { return m_notice; }
    QString error() const { return m_error; }
    bool watching() const { return m_watching; }
    // Someone is looking: follow a transfer closely.
    void setWatching(bool watching);
    // What run() reports when the daemon does not answer at all.
    void setUnreachableText(const QString &text) { m_unreachable = text; }

    Q_INVOKABLE void refresh();
    // run sends a request that changes something. done is shown for a moment
    // when it succeeds; the daemon's own message stays when it fails.
    Q_INVOKABLE void run(const QString &method, const QString &path, const QJsonValue &body = {},
                         const QString &done = {});
    // call sends a request whose reply matters: it comes back in replied()
    // with the number returned here.
    Q_INVOKABLE int call(const QString &method, const QString &path, const QJsonValue &body = {});
    Q_INVOKABLE void clearError() { setError({}); }
    // report shows the error of a call(), as run() does for its own.
    Q_INVOKABLE void report(const QString &error) { setError(error.isEmpty() ? m_unreachable : error); }

signals:
    void changed();
    void busyChanged();
    void noticeChanged();
    void errorChanged();
    void watchingChanged();
    void replied(int id, bool ok, const QJsonValue &reply, const QString &error);
    // Everything the daemon publishes, past events first when the window
    // opens: compare their time before reacting to one.
    void published(const QJsonObject &event);

private:
    Request *send(const QByteArray &method, const QString &path, const QByteArray &body = {}, bool stream = false);
    void refreshed();
    void follow();
    void schedule();
    void setNotice(const QString &notice);
    void setError(const QString &error);

    QString m_socket;
    bool m_online = false, m_loaded = false, m_watching = false;
    QJsonObject m_overview;

    bool m_refreshing = false, m_again = false, m_failed = false;
    int m_pending = 0;
    QJsonObject m_next;

    Request *m_events = nullptr;
    QTimer m_debounce, m_poll, m_noticeTimer;

    int m_busy = 0, m_lastCall = 0;
    QHash<int, QString> m_runs;
    QString m_notice, m_error, m_unreachable;
};
