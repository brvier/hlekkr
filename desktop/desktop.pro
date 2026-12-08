# Desktop application: a Qt Quick client of the daemon's local API
# (docs/DECISIONS.md D55). Built by bin/build.
QT += core gui network qml quick quickcontrols2

CONFIG += c++17 release
TEMPLATE = app

include(brand.pri)
TARGET = $$BRAND_NAME

HEADERS += \
    src/daemon.h \
    src/catalog.h \
    src/theme.h

SOURCES += \
    src/main.cpp \
    src/daemon.cpp \
    src/catalog.cpp \
    src/theme.cpp

RESOURCES += src/resources.qrc
