#pragma once

#include <QDateTime>
#include <QElapsedTimer>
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
    // What finished() gives instead of a status: the daemon could not be
    // reached; it was, and then said nothing for too long; it was, and then
    // closed the connection without an answer.
    enum { Unreachable = 0, Silent = -1, Cut = -2 };

    // patience: how long the daemon may say nothing, in milliseconds.
    // stream: the body is a flow of lines (the events), handed over one by
    // one instead of kept.
    Request(const QString &socket, const QByteArray &method, const QString &path, const QByteArray &body,
            int patience, bool stream, QObject *parent);
    ~Request() override;

signals:
    void line(const QByteArray &line);
    void finished(int status, const QByteArray &body);

private:
    void read();
    void done(int status);

    QLocalSocket m_socket;
    QTimer m_patience;
    QByteArray m_out, m_in;
    bool m_stream;
    bool m_head = false, m_done = false;
    int m_status = Unreachable;
};

// The daemon as the window sees it: what it knows (the overview), whether it
// answers, and the requests that change something. It talks to the local API
// itself, so the application needs no other program than the daemon.
class Daemon : public QObject {
    Q_OBJECT
    Q_PROPERTY(bool online READ online NOTIFY changed)
    Q_PROPERTY(bool silent READ silent NOTIFY changed)
    Q_PROPERTY(bool loaded READ loaded NOTIFY changed)
    Q_PROPERTY(QJsonObject overview READ overview NOTIFY changed)
    Q_PROPERTY(bool busy READ busy NOTIFY busyChanged)
    Q_PROPERTY(QJsonObject code READ code NOTIFY codeChanged)
    Q_PROPERTY(QString notice READ notice NOTIFY noticeChanged)
    Q_PROPERTY(QString error READ error NOTIFY errorChanged)
    Q_PROPERTY(bool watching READ watching WRITE setWatching NOTIFY watchingChanged)

public:
    explicit Daemon(const QString &socket = {}, QObject *parent = nullptr);

    // Where the daemon listens when nothing else is said (core/config).
    static QString defaultSocket();

    bool online() const { return m_online; }
    // Not online, but not stopped either: it takes connections and does not
    // answer them.
    bool silent() const { return m_silent; }
    bool loaded() const { return m_loaded; }
    // { status, folders, devices }: GET /status, /folders and /devices.
    QJsonObject overview() const { return m_overview; }
    // Something was asked, and the overview does not say yet what became of
    // it: the reply is awaited, or the overview that follows it.
    bool busy() const { return m_busy; }
    // The pairing code to show, as POST /pairing gave it; empty without one.
    QJsonObject code() const { return m_code; }
    QString notice() const { return m_notice; }
    QString error() const { return m_error; }
    bool watching() const { return m_watching; }
    // Someone is looking: follow a transfer closely.
    void setWatching(bool watching);
    // The reason of a failure when the daemon gives none: it is not there, or
    // it is and nobody knows what it has done.
    void setUnreachableText(const QString &text) { m_unreachable = text; }
    void setSilentText(const QString &text) { m_stuck = text; }
    // How a failure is told: %1 is what was asked, %2 the reason.
    void setFailureText(const QString &text) { m_failure = text; }
    // What it is called to show a pairing code, and to cancel one.
    void setCodeNames(const QString &show, const QString &cancel) { m_showName = show; m_cancelName = cancel; }
    // How long a read and an action wait for the daemon, in milliseconds,
    // before it is said to be stuck.
    void setPatience(int read, int action) { m_readPatience = read; m_actionPatience = action; }
    // finish is for a program that ends: it cancels the code on show and
    // waits, ms at most, for the daemon to have answered what was asked.
    void finish(int ms);

    Q_INVOKABLE void refresh();
    // call sends a request that someone made to change something. Its reply
    // comes back in replied() with the number returned here; it is for the
    // caller to show the error, which report() does.
    Q_INVOKABLE int call(const QString &method, const QString &path, const QJsonValue &body = {});
    // run is a call that reports for itself, as announce has it do.
    Q_INVOKABLE void run(const QString &method, const QString &path, const QJsonValue &body, const QJsonObject &words);
    // showCode asks for a pairing code, with the grant that POST /pairing
    // takes. There is one at a time, and none out of sight: a code opens the
    // group to whoever has it. The one before is cancelled first; dropCode
    // cancels the one on show, or the one on its way as soon as it is there.
    Q_INVOKABLE void showCode(const QJsonValue &grant);
    Q_INVOKABLE void dropCode();
    // announce has the outcome of a call shown, for a view that may be gone by
    // then: words.done for a moment when it succeeds; when it fails, the
    // reason, until it is dismissed, after what was asked (words.name).
    // words.undone says it better when it is certain that nothing was done.
    // words.lost takes the place of words.done, and stays like a failure, when
    // the reply gave something that nobody has seen.
    Q_INVOKABLE void announce(int id, const QJsonObject &words) { m_runs.insert(id, words); }
    Q_INVOKABLE void clearError() { setError({}); }
    Q_INVOKABLE void report(const QString &error) { setError(error); }

signals:
    void changed();
    void busyChanged();
    void codeChanged();
    // The device that has used the code on show, by its name.
    void codeUsed(const QString &name);
    // The code on show is worth nothing any more: the daemon has started again
    // since it gave it.
    void codeLost();
    void noticeChanged();
    void errorChanged();
    void watchingChanged();
    // error is never empty when ok is false.
    void replied(int id, bool ok, const QJsonValue &reply, const QString &error);
    // Everything the daemon publishes, past events first when the window
    // opens: compare their time before reacting to one.
    void published(const QJsonObject &event);

private:
    Request *send(const QByteArray &method, const QString &path, const QByteArray &body, int patience,
                  bool stream = false);
    void refreshed();
    void follow();
    void soon();
    void schedule();
    void settle();
    int start(const QString &method, const QString &path, const QJsonValue &body = {});
    QString failure(const QJsonObject &words, const QString &error, bool away) const;
    void forgetCode();
    void nextCode();
    void codeReplied(bool ok, const QJsonObject &reply, const QString &error, bool away);
    void setCode(const QJsonObject &code);
    void setNotice(const QString &notice);
    void setError(const QString &error);

    QString m_socket;
    // An action may take long: more than what the daemon allows itself for
    // the longest one, a pairing that finds nobody (a minute).
    int m_readPatience = 10000, m_actionPatience = 90000;
    bool m_online = false, m_silent = false, m_loaded = false, m_watching = false;
    QJsonObject m_overview;

    bool m_refreshing = false, m_again = false, m_failed = false, m_unanswered = false;
    int m_pending = 0;
    QJsonObject m_next;

    Request *m_events = nullptr;
    QTimer m_debounce, m_poll, m_noticeTimer;
    QElapsedTimer m_sinceRead;

    // The overviews are numbered: the last one asked for, the last one read,
    // and the first one that shows what the last action did.
    int m_asked = 0, m_read = 0, m_awaited = 0;
    int m_calls = 0, m_lastCall = 0;
    bool m_busy = false;
    QHash<int, QJsonObject> m_runs;

    // The code on show, when the daemon gave its last one and until when it can
    // be used, what the window wants, and the request in progress about it,
    // which asks for a code or cancels one.
    enum class Wish { None, Shown, New };
    QJsonObject m_code;
    QDateTime m_codeSince, m_codeEnd;
    QJsonValue m_codeGrant;
    Wish m_codeWish = Wish::None;
    int m_codeCall = 0;
    bool m_cancelling = false;

    QString m_notice, m_error;
    QString m_unreachable, m_stuck, m_failure, m_showName, m_cancelName;
};
