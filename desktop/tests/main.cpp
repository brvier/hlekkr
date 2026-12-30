#include <QtTest>

#include <algorithm>
#include <csignal>
#include <memory>

#include "app.h"
#include "suites.h"

// Runs every test class. A test named on the command line runs in the class
// that has it, and the other classes are left out.
int main(int argc, char *argv[]) {
    if (argc > 1 && qstrcmp(argv[1], "--application") == 0)
        return application(argc - 1, argv + 1);
    // A client that leaves in the middle of a reply is no reason to stop. Qt
    // sees to it once in a process, and QtTest undoes it after each class.
    std::signal(SIGPIPE, SIG_IGN);
    Application app(argc, argv);
    app.setAttribute(Qt::AA_Use96Dpi, true);

    const auto has = [](const QObject *suite, const QString &argument) {
        return suite->metaObject()->indexOfMethod(argument.section(':', 0, 0).toLatin1() + "()") >= 0;
    };
    const std::unique_ptr<QObject> suites[] = {std::unique_ptr<QObject>(desktopTests()),
                                               std::unique_ptr<QObject>(windowTests()),
                                               std::unique_ptr<QObject>(printerTests())};
    const QStringList arguments = app.arguments();
    int failures = 0;
    for (const auto &suite : suites) {
        QStringList kept;
        bool elsewhere = false, here = false;
        for (const QString &argument : arguments) {
            const bool known = std::any_of(std::begin(suites), std::end(suites),
                                           [&](const auto &other) { return has(other.get(), argument); });
            if (known && !has(suite.get(), argument)) {
                elsewhere = true;
                continue;
            }
            here = here || known;
            kept << argument;
        }
        if (here || !elsewhere)
            failures += QTest::qExec(suite.get(), kept);
    }
    return failures;
}
