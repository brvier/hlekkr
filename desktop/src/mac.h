#pragma once

#include <QIcon>
#include <QMenu>
#include <QObject>
#include <QSystemTrayIcon>

#include "catalog.h"

// What the application does with macOS itself (docs/DECISIONS.md D241): the
// daemon it carries, which the system starts with the session; the icon in
// the menu bar; the notifications. The window sees it as "mac", null on the
// other systems.
class Mac : public QObject {
    Q_OBJECT
    // Who runs the daemon:
    //   "none"      this build carries no daemon;
    //   "manual"    the person installed the launchd agent (README.md);
    //   "misplaced" the application is not where it will stay (the disk
    //               image, or the copy macOS runs a download from);
    //   "off"       nobody yet: enable() does it;
    //   "approval"  the system waits for the person, in its settings;
    //   "on"        the system starts it with the session.
    Q_PROPERTY(QString background READ background NOTIFY backgroundChanged)

public:
    explicit Mac(const Catalog &strings, QObject *parent = nullptr);
    ~Mac() override;

    QString background() const { return m_background; }

    // The system starts the daemon now, and with each session.
    Q_INVOKABLE void enable();
    Q_INVOKABLE void openSettings();
    // updated: the daemon runs in this version. The one of the application
    // that was replaced is still running after an update: once, the system
    // starts it again.
    Q_INVOKABLE void updated(const QString &version);
    // What the menu bar shows: the state (Model.barState) and its text.
    Q_INVOKABLE void showState(const QString &state, const QString &text);
    Q_INVOKABLE void notify(const QString &title, const QString &body);
    // An application whose window is closed leaves the Dock, not the menu bar.
    Q_INVOKABLE void windowShown(bool shown);

    static QIcon menuBarIcon(const QString &state);

signals:
    void backgroundChanged();
    // The window is wanted: at the start unless the session started the
    // application, from the menu bar, or from a notification.
    void openRequested();
    void failed(const QString &error);

protected:
    bool eventFilter(QObject *watched, QEvent *event) override;

private:
    void refresh();
    void disable();
    void setLoginItem(bool on);
    void launched(bool atLogin);

    QString m_background, m_state;
    bool m_launched = false, m_restarted = false;
    QMenu m_menu;
    QAction *m_text, *m_sync, *m_login;
    QSystemTrayIcon m_tray;
    void *m_observer = nullptr;
};
