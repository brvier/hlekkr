#pragma once

#include <QObject>
#include <QStringList>

#include <functional>

class QPainter;
class QPrinter;
class QRect;

// Prints the recovery sheet through the system's print dialog: a printer, or
// a PDF where none is set up. Nothing is written by the application itself;
// what the person chooses in the dialog is theirs.
class Printer : public QObject {
    Q_OBJECT

public:
    using QObject::QObject;

    // Asks where to print, then prints, on as many pages as it takes. Returns
    // how many that is, 0 when the person cancels, -1 when the sheet did not
    // go out whole: a page that is missing makes the others useless.
    // lines go under the title; text is the sheet as typed back, in a
    // fixed-width font; qrRows its QR code ("1" a dark module); footer is
    // written on each page, with its number in %1 and how many there are
    // in %2.
    Q_INVOKABLE int printSheet(const QString &title, const QStringList &lines, const QString &text,
                               const QStringList &qrRows, const QString &footer);

    // What printSheet does once the printer is chosen.
    static int print(QPrinter &printer, const QString &title, const QStringList &lines, const QString &text,
                     const QStringList &qrRows, const QString &footer);

    // Draws the sheet in page, and again after each newPage, which says
    // whether there is one. Returns how many pages were drawn, 0 if not all
    // of the sheet is on them.
    static int paintSheet(QPainter &painter, const QRect &page, const QString &title, const QStringList &lines,
                          const QString &text, const QStringList &qrRows, const QString &footer = {},
                          const std::function<bool()> &newPage = {});
};
