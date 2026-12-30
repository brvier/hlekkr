# Tests of the desktop application: its C++ side against a fake daemon, and
# the window itself loaded without a display. Run by bin/test.
QT += core gui network qml quick quickcontrols2 widgets printsupport testlib

CONFIG += c++17 testcase
CONFIG -= app_bundle
TARGET = desktop_tests
TEMPLATE = app

include(../brand.pri)
INCLUDEPATH += ../src

HEADERS += \
    fake_daemon.h \
    suites.h \
    ../src/app.h \
    ../src/daemon.h \
    ../src/catalog.h \
    ../src/printer.h \
    ../src/theme.h

SOURCES += \
    main.cpp \
    application.cpp \
    desktop_tests.cpp \
    window_tests.cpp \
    printer_tests.cpp \
    ../src/daemon.cpp \
    ../src/catalog.cpp \
    ../src/printer.cpp \
    ../src/theme.cpp

RESOURCES += ../src/resources.qrc fixtures.qrc
