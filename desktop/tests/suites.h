#pragma once

class QObject;

// The test classes, one per file; main.cpp runs them.
QObject *desktopTests();
QObject *windowTests();
QObject *printerTests();

// The application, run instead of the tests when the first argument says what
// a person does with it (application.cpp).
int application(int argc, char **argv);
