#include "printer.h"

#include <QFontDatabase>
#include <QPainter>
#include <QPrintDialog>
#include <QPrinter>

bool Printer::printSheet(const QString &title, const QStringList &lines, const QString &text,
                         const QStringList &qrRows) {
    QPrinter printer(QPrinter::HighResolution);
    printer.setDocName(title);
    printer.setPageMargins(QMarginsF(20, 20, 20, 20), QPageLayout::Millimeter);
    // The system's dialog: it lists the printers, and offers a PDF file
    // where there are none.
    QPrintDialog dialog(&printer);
    dialog.setWindowTitle(title);
    dialog.setOption(QAbstractPrintDialog::PrintToFile, true);
    if (dialog.exec() != QDialog::Accepted)
        return false;
    QPainter painter;
    if (!painter.begin(&printer))
        return false;
    paintSheet(painter, painter.viewport(), title, lines, text, qrRows);
    return painter.end();
}

void Printer::paintSheet(QPainter &painter, const QRect &page, const QString &title, const QStringList &lines,
                         const QString &text, const QStringList &qrRows) {
    painter.save();
    painter.fillRect(page, Qt::white);
    painter.setPen(Qt::black);
    int y = page.top();
    const auto block = [&](const QFont &font, const QString &content, int wrap = Qt::TextWordWrap) {
        painter.setFont(font);
        const QRect area(page.left(), y, page.width(), page.bottom() - y);
        const QRect used = painter.boundingRect(area, wrap, content);
        painter.drawText(area, wrap, content);
        y += used.height();
    };

    QFont heading = QFontDatabase::systemFont(QFontDatabase::TitleFont);
    heading.setPointSizeF(18);
    heading.setBold(true);
    block(heading, title);
    QFont body = QFontDatabase::systemFont(QFontDatabase::GeneralFont);
    body.setPointSizeF(10);
    y += painter.fontMetrics().height() / 2;
    block(body, lines.join('\n'));
    y += painter.fontMetrics().height();

    // The text to type back: fixed width, so that its groups line up.
    QFont fixed = QFontDatabase::systemFont(QFontDatabase::FixedFont);
    fixed.setPointSizeF(11);
    block(fixed, text.trimmed(), Qt::TextWrapAnywhere);
    y += painter.fontMetrics().height() * 2;

    // The QR code, with the quiet zone readers need around it.
    const int size = int(qrRows.size());
    if (size > 0) {
        const int side = qMin(page.width() / 2, page.bottom() - y);
        const int module = side / (size + 8);
        if (module > 0) {
            const int left = page.left() + (page.width() - module * (size + 8)) / 2 + module * 4;
            const int top = y + module * 4;
            for (int row = 0; row < size; row++)
                for (int column = 0; column < qrRows[row].size(); column++)
                    if (qrRows[row][column] == u'1')
                        painter.fillRect(left + column * module, top + row * module, module, module, Qt::black);
        }
    }
    painter.restore();
}
