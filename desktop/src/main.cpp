// The desktop application: a window on what the daemon synchronizes, its
// devices and its problems. It is a client of the daemon's local API, like
// the command-line client; the daemon does the work, with or without it.

#include <QCommandLineParser>
#include <QIcon>
#include <QQmlApplicationEngine>
#include <QQuickStyle>
#include <QStyleHints>
#include <QUrl>

#include "app.h"
#if defined(Q_OS_MACOS)
#include "mac.h"
#endif

int main(int argc, char *argv[]) {
    Application app(argc, argv);
    app.setApplicationName(BRAND_NAME);
    app.setApplicationDisplayName(BRAND_DISPLAY);
    app.setApplicationVersion(APP_VERSION);

    // Matches the window to its .desktop file, so that the compositor
    // (Wayland app_id) and the launcher pick up the installed icon. Where
    // there is no icon theme (macOS), the bundle's icon stays.
    app.setDesktopFileName(BRAND_NAME);
    const QIcon icon = QIcon::fromTheme(BRAND_NAME);
    if (!icon.isNull())
        app.setWindowIcon(icon);

    QCommandLineParser parser;
    parser.addHelpOption();
    parser.addVersionOption();
    parser.addOption({"socket", "Socket de l'API locale du démon (par défaut : celui du démon).", "CHEMIN"});
    parser.addOption({"language", "Langue de l'interface, fr ou en (par défaut : celle du bureau).", "CODE"});
    parser.addOption({"view", "Vue ouverte au démarrage : sheet (fiche de secours), pair ou new-folder.", "VUE"});
    parser.process(app);
    const QString view = parser.value("view");
    if (!view.isEmpty() && !QStringList{"sheet", "pair", "new-folder"}.contains(view))
        parser.showMessageAndExit(QCommandLineParser::MessageType::Error, "Vue inconnue : " + view + "\n", 2);

    QQuickStyle::setStyle("Material");

    Catalog strings(parser.value("language"));
    Theme theme;
    Daemon daemon(parser.value("socket"));
    QObject *system = nullptr;

#if defined(Q_OS_MACOS)
    // The frame of the window is the system's: it takes the palette's side,
    // dark or light, whichever the system itself is on.
    const auto frame = [&] {
        app.styleHints()->setColorScheme(theme.dark() ? Qt::ColorScheme::Dark : Qt::ColorScheme::Light);
    };
    QObject::connect(&theme, &Theme::changed, &app, frame);
    frame();
    // Closing the window leaves the application in the menu bar.
    Mac mac(strings);
    system = &mac;
    app.setQuitOnLastWindowClosed(false);
#endif

    QQmlApplicationEngine engine;
    exposeToQml(engine, &daemon, &strings, &theme, view, system);
    engine.load(QUrl("qrc:/Main.qml"));
    if (engine.rootObjects().isEmpty())
        return 1;

    const int code = app.exec();
    // The window is closed: the pairing code it may have shown stops working,
    // and what was asked last has reached the daemon, before this ends.
    daemon.finish(3000);
    return code;
}
