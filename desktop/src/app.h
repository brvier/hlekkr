#pragma once

#include <QFontDatabase>
#include <QLocale>
#include <QQmlContext>
#include <QQmlEngine>
#include <QVariantMap>

#include "daemon.h"
#include "catalog.h"
#include "printer.h"
#include "theme.h"

// What the QML sees of the C++ side, for the application and for the test
// that loads the window: daemon, strings, theme, the printer, the view to
// open on, what is macOS's own (mac.h, null elsewhere), and the names derived from the project's (as core/brand derives
// them).
inline void exposeToQml(QQmlEngine &engine, Daemon *daemon, Catalog *strings, Theme *theme,
                        const QString &startView = {}, QObject *mac = nullptr) {
    daemon->setUnreachableText(strings->t("error.daemon"));
    // Numbers and dates follow the language of the texts.
    QLocale::setDefault(QLocale(strings->language()));
    QQmlContext *context = engine.rootContext();
    context->setContextProperty("daemon", daemon);
    context->setContextProperty("strings", strings);
    context->setContextProperty("theme", theme);
    context->setContextProperty("printer", new Printer(&engine));
    context->setContextProperty("fixedFont", QFontDatabase::systemFont(QFontDatabase::FixedFont));
    context->setContextProperty("startView", startView);
    context->setContextProperty("mac", mac);
    context->setContextProperty("brand", QVariantMap{
        {"name", BRAND_NAME},
        {"displayName", BRAND_DISPLAY},
        {"daemon", BRAND_NAME "d"},
        {"cli", BRAND_NAME "ctl"},
        {"version", APP_VERSION},
    });
}
