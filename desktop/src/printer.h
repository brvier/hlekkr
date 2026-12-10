#pragma once

#include <QObject>
#include <QStringList>

class QPainter;
class QRect;

// Prints the recovery sheet through the system's print dialog: a printer, or
// a PDF where none is set up. Nothing is written by the application itself;
// what the person chooses in the dialog is theirs.
class Printer : public QObject {
    Q_OBJECT

public:
    using QObject::QObject;

    // Asks where to print, then prints one page: false when the person
    // cancels. lines go under the title; text is the sheet as typed back,
    // in a fixed-width font; qrRows its QR code ("1" a dark module).
    Q_INVOKABLE bool printSheet(const QString &title, const QStringList &lines, const QString &text,
                                const QStringList &qrRows);

    // Draws that page in page: what the tests look at.
    static void paintSheet(QPainter &painter, const QRect &page, const QString &title, const QStringList &lines,
                           const QString &text, const QStringList &qrRows);
};
