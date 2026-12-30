# Desktop application: a Qt Quick client of the daemon's local API
# (docs/DECISIONS.md D55). Built by bin/build.
# widgets and printsupport: the system's print dialog, for the recovery sheet.
QT += core gui network qml quick quickcontrols2 widgets printsupport

CONFIG += c++17 release
TEMPLATE = app

include(brand.pri)
TARGET = $$BRAND_NAME

HEADERS += \
    src/daemon.h \
    src/catalog.h \
    src/printer.h \
    src/theme.h

SOURCES += \
    src/main.cpp \
    src/daemon.cpp \
    src/catalog.cpp \
    src/printer.cpp \
    src/theme.cpp

RESOURCES += src/resources.qrc

# macOS (D58): a bundle that carries the name people read, for both kinds of
# Mac, with the properties and the icon of packaging/macos. The system wants
# three numbers for a version: what follows them in a build between two
# releases is left out, and a build without a version says 0.0.0.
macos {
    TARGET = $$BRAND_DISPLAY
    QMAKE_APPLE_DEVICE_ARCHS = x86_64 arm64
    VERSION = $$replace(APP_VERSION, "^v?([0-9]+\\.[0-9]+\\.[0-9]+).*$", "\\1")
    !contains(VERSION, "[0-9]+\\.[0-9]+\\.[0-9]+"): VERSION = 0.0.0
    QMAKE_INFO_PLIST = $$PWD/../packaging/macos/Info.plist
    ICON = $$PWD/../packaging/macos/app.icns

    # The daemon's agent, the menu bar, the notifications (D241).
    HEADERS += src/mac.h
    OBJECTIVE_SOURCES += src/mac.mm
    QMAKE_OBJECTIVE_CFLAGS += -fobjc-arc
    LIBS += -framework AppKit -framework ServiceManagement -framework UserNotifications
    AGENT.files = $$PWD/../packaging/macos/fr.rvier.hlekkr.daemon.plist
    AGENT.path = Contents/Library/LaunchAgents
    FRENCH.files = $$PWD/../packaging/macos/fr.lproj/InfoPlist.strings
    FRENCH.path = Contents/Resources/fr.lproj
    QMAKE_BUNDLE_DATA += AGENT FRENCH
}
