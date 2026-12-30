#include <QQuickWindow>
#include <QTimer>

#include "suites.h"

// The program itself, for a test to run in a process of its own: how it ends
// is part of what it does.
#define main applicationMain
#include "../src/main.cpp"
#undef main

static QByteArray gesture;

// Someone who opens the application on its pairing view, asks for a code, and
// leaves: "close" and "quit" once the code is there, "hurry" before.
static void person() {
    if (gesture.isEmpty())
        return;
    auto *timer = new QTimer(QCoreApplication::instance());
    QObject::connect(timer, &QTimer::timeout, timer, [timer] {
        // Not always the first: the menu bar of a Mac has windows too.
        QWindow *window = nullptr;
        QObject *pair = nullptr;
        for (QWindow *each : QGuiApplication::topLevelWindows())
            if (QObject *found = each->findChild<QObject *>("pairView")) {
                window = each;
                pair = found;
            }
        if (!pair)
            return;
        static bool asked = false;
        if (!asked) {
            asked = true;
            QMetaObject::invokeMethod(pair, "show");
        }
        if (gesture != "hurry" && pair->property("offer").isNull())
            return;
        timer->stop();
        if (gesture == "quit")
            QCoreApplication::quit();
        else
            window->close();
    });
    timer->start(20);
}
Q_COREAPP_STARTUP_FUNCTION(person)

int application(int argc, char **argv) {
    gesture = argv[1];
    return applicationMain(argc - 1, argv + 1);
}
