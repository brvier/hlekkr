#include "mac.h"

#import <AppKit/AppKit.h>
#import <ServiceManagement/ServiceManagement.h>
#import <UserNotifications/UserNotifications.h>

#include <QApplication>
#include <QDir>
#include <QEvent>
#include <QFile>
#include <QPainter>
#include <QPointer>
#include <QProcess>
#include <unistd.h>

// The agent inside the application (packaging/macos), and the one a person
// installs by hand: two names, so that neither replaces the other.
static NSString *const AGENT = @"fr.rvier." BRAND_NAME ".daemon";
static const char MANUAL_AGENT[] = "/Library/LaunchAgents/fr.rvier." BRAND_NAME "d.plist";

static SMAppService *agent() {
    return [SMAppService agentServiceWithPlistName:[AGENT stringByAppendingString:@".plist"]];
}

// Notifications need a bundle: without one the system ends the program.
static bool bundled() { return NSBundle.mainBundle.bundleIdentifier != nil; }

Mac::Mac(const Catalog &strings, QObject *parent) : QObject(parent) {
    m_text = m_menu.addAction(QString());
    m_text->setEnabled(false);
    m_menu.addSeparator();
    connect(m_menu.addAction(strings.t("mac.open").arg(BRAND_DISPLAY)), &QAction::triggered, this, &Mac::openRequested);
    m_menu.addSeparator();
    m_sync = m_menu.addAction(strings.t("mac.sync"));
    m_sync->setCheckable(true);
    connect(m_sync, &QAction::triggered, this, [this](bool on) { on ? enable() : disable(); });
    m_login = m_menu.addAction(strings.t("mac.login"));
    m_login->setCheckable(true);
    connect(m_login, &QAction::triggered, this, &Mac::setLoginItem);
    m_menu.addSeparator();
    connect(m_menu.addAction(strings.t("mac.quit").arg(BRAND_DISPLAY)), &QAction::triggered, qApp, &QCoreApplication::quit);
    // The person may have changed something in the system's settings.
    connect(&m_menu, &QMenu::aboutToShow, this, &Mac::refresh);

    m_tray.setContextMenu(&m_menu);
    showState("offline", strings.t("state.offline"));
    m_tray.show();
    refresh();

    // Only the event that started the application says whether the session did.
    QPointer<Mac> self(this);
    m_observer = (__bridge_retained void *)[NSNotificationCenter.defaultCenter
        addObserverForName:NSApplicationDidFinishLaunchingNotification
                    object:nil
                     queue:nil
                usingBlock:^(NSNotification *) {
                    NSAppleEventDescriptor *event = NSAppleEventManager.sharedAppleEventManager.currentAppleEvent;
                    const bool atLogin = event.eventID == kAEOpenApplication
                        && [event paramDescriptorForKeyword:keyAEPropData].enumCodeValue == keyAELaunchedAsLogInItem;
                    if (self)
                        self->launched(atLogin);
                }];
    qApp->installEventFilter(this);
}

Mac::~Mac() {
    id observer = (__bridge_transfer id)m_observer;
    [NSNotificationCenter.defaultCenter removeObserver:observer];
}

void Mac::launched(bool atLogin) {
    if (atLogin)
        windowShown(false);
    else
        emit openRequested();
    // The activation that comes with the start is not a request.
    QMetaObject::invokeMethod(this, [this] { m_launched = true; }, Qt::QueuedConnection);
}

// The application opened again from the Finder or a notification.
bool Mac::eventFilter(QObject *watched, QEvent *event) {
    if (m_launched && watched == qApp && event->type() == QEvent::ApplicationActivate) {
        refresh();
        if (NSApp.activationPolicy == NSApplicationActivationPolicyAccessory)
            emit openRequested();
    }
    return QObject::eventFilter(watched, event);
}

void Mac::refresh() {
    const QString app = QString::fromNSString(NSBundle.mainBundle.bundlePath);
    const SMAppServiceStatus status = bundled() ? agent().status : SMAppServiceStatusNotFound;
    QString background;
    if (!QFile::exists(app + "/Contents/MacOS/" BRAND_NAME "d"))
        background = "none";
    else if (QFile::exists(QDir::homePath() + MANUAL_AGENT))
        background = "manual";
    else if (status == SMAppServiceStatusEnabled)
        background = "on";
    else if (app.startsWith("/Volumes/") || app.contains("/AppTranslocation/"))
        background = "misplaced";
    else if (status == SMAppServiceStatusRequiresApproval)
        background = "approval";
    else
        background = "off";
    m_sync->setVisible(background == "on" || background == "off" || background == "approval");
    m_sync->setChecked(background == "on");
    m_login->setVisible(background != "none" && background != "misplaced");
    m_login->setChecked(bundled() && SMAppService.mainAppService.status == SMAppServiceStatusEnabled);
    if (background == m_background)
        return;
    m_background = background;
    emit backgroundChanged();
}

void Mac::enable() {
    NSError *error = nil;
    const bool done = [agent() registerAndReturnError:&error];
    refresh();
    // Waiting for the person is not a failure: the window says what to do.
    if (!done && m_background != "approval")
        emit failed(QString::fromNSString(error.localizedDescription));
    if (m_background == "on")
        [UNUserNotificationCenter.currentNotificationCenter
            requestAuthorizationWithOptions:UNAuthorizationOptionAlert | UNAuthorizationOptionSound
                          completionHandler:^(BOOL, NSError *){}];
}

void Mac::disable() {
    NSError *error = nil;
    if (![agent() unregisterAndReturnError:&error])
        emit failed(QString::fromNSString(error.localizedDescription));
    refresh();
}

void Mac::setLoginItem(bool on) {
    NSError *error = nil;
    SMAppService *item = SMAppService.mainAppService;
    if (!(on ? [item registerAndReturnError:&error] : [item unregisterAndReturnError:&error]))
        emit failed(QString::fromNSString(error.localizedDescription));
    refresh();
}

void Mac::openSettings() { [SMAppService openSystemSettingsLoginItems]; }

void Mac::updated(const QString &version) {
    if (m_restarted || m_background != "on" || version.isEmpty() || version == APP_VERSION)
        return;
    m_restarted = true;
    QProcess::startDetached("/bin/launchctl",
                            {"kickstart", "-k", QStringLiteral("gui/%1/%2").arg(getuid()).arg(QString::fromNSString(AGENT))});
}

void Mac::showState(const QString &state, const QString &text) {
    m_text->setText(text);
    m_tray.setToolTip(QStringLiteral(BRAND_DISPLAY " : ") + text);
    if (state == m_state)
        return;
    m_state = state;
    m_tray.setIcon(menuBarIcon(state));
}

// The chain of the icon (docs/img/icon.py), in one color that the system
// chooses: paler when the daemon does not answer, with a dot for a problem.
QIcon Mac::menuBarIcon(const QString &state) {
    QIcon icon;
    for (const int scale : {1, 2}) {
        QPixmap pixmap(22 * scale, 22 * scale);
        pixmap.setDevicePixelRatio(scale);
        pixmap.fill(Qt::transparent);
        QPainter painter(&pixmap);
        painter.setRenderHint(QPainter::Antialiasing);
        const QColor color(0, 0, 0, state == "offline" || state == "silent" ? 100 : 255);
        // Each link passes over the one before it, with a gap around it.
        for (const double x : {5.4, 11.0, 16.6}) {
            painter.setCompositionMode(QPainter::CompositionMode_Clear);
            painter.setPen(QPen(Qt::black, 3.2));
            painter.drawEllipse(QPointF(x, 11), 4.0, 3.2);
            painter.setCompositionMode(QPainter::CompositionMode_SourceOver);
            painter.setPen(QPen(color, 1.6));
            painter.drawEllipse(QPointF(x, 11), 4.0, 3.2);
        }
        if (state == "problem") {
            painter.setPen(Qt::NoPen);
            painter.setCompositionMode(QPainter::CompositionMode_Clear);
            painter.drawEllipse(QPointF(17.6, 5.6), 4.4, 4.4);
            painter.setCompositionMode(QPainter::CompositionMode_SourceOver);
            painter.setBrush(Qt::black);
            painter.drawEllipse(QPointF(17.6, 5.6), 3.0, 3.0);
        }
        painter.end();
        icon.addPixmap(pixmap);
    }
    icon.setIsMask(true);
    return icon;
}

void Mac::notify(const QString &title, const QString &body) {
    if (!bundled())
        return;
    UNMutableNotificationContent *content = [[UNMutableNotificationContent alloc] init];
    content.title = title.toNSString();
    content.body = body.toNSString();
    content.sound = UNNotificationSound.defaultSound;
    UNNotificationRequest *request = [UNNotificationRequest requestWithIdentifier:NSUUID.UUID.UUIDString
                                                                          content:content
                                                                          trigger:nil];
    UNUserNotificationCenter *center = UNUserNotificationCenter.currentNotificationCenter;
    // Asked once by the system, which remembers the answer.
    [center requestAuthorizationWithOptions:UNAuthorizationOptionAlert | UNAuthorizationOptionSound
                          completionHandler:^(BOOL granted, NSError *) {
                              if (granted)
                                  [center addNotificationRequest:request withCompletionHandler:nil];
                          }];
}

void Mac::windowShown(bool shown) {
    NSApp.activationPolicy = shown ? NSApplicationActivationPolicyRegular : NSApplicationActivationPolicyAccessory;
}
