// The desktop application: a window on what the daemon synchronizes, its
// devices and its problems. It is a client of the daemon's local API, like
// the command-line client; the daemon does the work, with or without it.

#include <QCommandLineParser>
#include <QGuiApplication>
#include <QIcon>
#include <QQmlApplicationEngine>
#include <QQuickStyle>
#include <QUrl>

#include "app.h"

int main(int argc, char *argv[]) {
    QGuiApplication app(argc, argv);
    app.setApplicationName(BRAND_NAME);
    app.setApplicationDisplayName(BRAND_DISPLAY);
    app.setApplicationVersion(APP_VERSION);

    // Matches the window to its .desktop file, so that the compositor
    // (Wayland app_id) and the launcher pick up the installed icon.
    app.setDesktopFileName(BRAND_NAME);
    app.setWindowIcon(QIcon::fromTheme(BRAND_NAME));

    QCommandLineParser parser;
    parser.addHelpOption();
    parser.addVersionOption();
    parser.addOption({"socket", "Socket de l'API locale du démon (par défaut : celui du démon).", "CHEMIN"});
    parser.addOption({"language", "Langue de l'interface, fr ou en (par défaut : celle du bureau).", "CODE"});
    parser.process(app);

    QQuickStyle::setStyle("Material");

    Catalog strings(parser.value("language"));
    Theme theme;
    Daemon daemon(parser.value("socket"));

    QQmlApplicationEngine engine;
    exposeToQml(engine, &daemon, &strings, &theme);
    engine.load(QUrl("qrc:/Main.qml"));
    if (engine.rootObjects().isEmpty())
        return 1;

    return app.exec();
}
