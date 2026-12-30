#include "printer.h"

#include <QFile>
#include <QFontDatabase>
#include <QPainter>
#include <QPrintDialog>
#include <QPrinter>
#include <QTextLayout>
#include <QtMath>

namespace {

// The pages of a sheet, filled from the top. Without a painter they are only
// counted: each one says how many there are.
class Pages {
public:
    // turn goes to the next page once the current one is full, and says
    // whether there is one.
    Pages(QPaintDevice *device, const QRect &page, QPainter *painter, std::function<bool()> turn)
        : m_device(device), m_page(page), m_painter(painter), m_turn(std::move(turn)), m_y(page.top()) {}

    int count() const { return m_count; }
    // Whether everything found its place.
    bool complete() const { return m_complete; }
    // How much of the page is taken.
    qreal used() const { return m_y - m_page.top(); }

    // text writes a paragraph line by line, each one whole.
    void text(const QString &paragraph, const QFont &font, QTextOption::WrapMode wrap) {
        QTextLayout layout(paragraph, font, m_device);
        QTextOption option;
        option.setWrapMode(wrap);
        layout.setTextOption(option);
        layout.beginLayout();
        for (QTextLine line = layout.createLine(); line.isValid(); line = layout.createLine()) {
            line.setLineWidth(m_page.width());
            room(line.height());
            if (m_painter)
                line.draw(m_painter, QPointF(m_page.left(), m_y));
            m_y += line.height();
        }
        layout.endLayout();
    }

    // gap leaves a blank between two parts.
    void gap(qreal height) { m_y += height; }

    // together goes to the next page when a part has room there for all of its
    // height, and not here.
    void together(qreal height) {
        if (height <= m_page.height())
            room(height);
    }

    // qr draws a QR code (its quiet zone is in the rows), half as wide as the
    // page. It takes more, or the next page, rather than have modules too
    // small to be read back from paper: half a millimeter.
    void qr(const QStringList &rows) {
        const int cells = int(rows.size());
        const int smallest = qCeil(m_device->logicalDpiX() / 25.4 / 2);
        const int module = qMin(qMax(m_page.width() / 2 / cells, smallest), qMin(m_page.width(), m_page.height()) / cells);
        m_complete = m_complete && module > 0;
        room(module * cells);
        if (m_painter) {
            const int left = m_page.left() + (m_page.width() - module * cells) / 2;
            const int top = qCeil(m_y);
            for (int row = 0; row < rows.size(); row++)
                for (int column = 0; column < rows[row].size(); column++)
                    if (rows[row][column] == u'1')
                        m_painter->fillRect(left + column * module, top + row * module, module, module, Qt::black);
        }
        m_y += module * cells;
    }

private:
    // room goes to the next page when what is left of this one is too short.
    void room(qreal height) {
        if (m_y + height <= m_page.top() + m_page.height() || m_y <= m_page.top())
            return;
        if (m_complete && !m_turn()) {
            m_complete = false;
            m_painter = nullptr;
        }
        m_count++;
        m_y = m_page.top();
    }

    QPaintDevice *m_device;
    QRect m_page;
    QPainter *m_painter;
    std::function<bool()> m_turn;
    qreal m_y;
    int m_count = 1;
    bool m_complete = true;
};

QFont font(QFontDatabase::SystemFont family, qreal points, bool bold = false) {
    QFont font = QFontDatabase::systemFont(family);
    font.setPointSizeF(points);
    font.setBold(bold);
    return font;
}

// The lines of a sheet's text: its prefix, then as many of its groups on each
// as the page has room for, eight at most. A line that the page would cut in two
// is harder to type back, and to tell from what stands at the foot of the page.
QStringList linesToType(const QString &text, const QFontMetricsF &font, qreal width) {
    QStringList groups = text.simplified().split(' ');
    QStringList lines{groups.takeFirst()};
    const qsizetype fit = qBound(1, int((width + font.horizontalAdvance(' ')) / font.horizontalAdvance("000000 ")), 8);
    for (qsizetype i = 0; i < groups.size(); i += fit)
        lines << groups.mid(i, fit).join(' ');
    return lines;
}

// A file can run out of disk without the printer saying so: a PDF is whole
// when its last line is there.
bool whole(const QString &path) {
    QFile file(path);
    return file.open(QIODevice::ReadOnly) && file.seek(qMax<qint64>(0, file.size() - 32)) && file.read(32).contains("%%EOF");
}

} // namespace

int Printer::printSheet(const QString &title, const QStringList &lines, const QString &text,
                        const QStringList &qrRows, const QString &footer) {
    QPrinter printer(QPrinter::HighResolution);
    printer.setDocName(title);
    printer.setPageMargins(QMarginsF(20, 20, 20, 20), QPageLayout::Millimeter);
    // The system's dialog: it lists the printers, and offers a PDF file
    // where there are none. A choice of pages has no sense here.
    QPrintDialog dialog(&printer);
    dialog.setWindowTitle(title);
    dialog.setOption(QAbstractPrintDialog::PrintToFile, true);
    dialog.setOption(QAbstractPrintDialog::PrintPageRange, false);
    if (dialog.exec() != QDialog::Accepted)
        return 0;
    return print(printer, title, lines, text, qrRows, footer);
}

int Printer::print(QPrinter &printer, const QString &title, const QStringList &lines, const QString &text,
                   const QStringList &qrRows, const QString &footer) {
    QPainter painter;
    if (!painter.begin(&printer))
        return -1;
    const int pages = paintSheet(painter, painter.viewport(), title, lines, text, qrRows, footer,
                                 [&printer] { return printer.newPage(); });
    const bool ended = painter.end();
    const QString file = printer.outputFileName();
    if (pages == 0 || !ended || printer.printerState() == QPrinter::Error || (!file.isEmpty() && !whole(file)))
        return -1;
    return pages;
}

int Printer::paintSheet(QPainter &painter, const QRect &page, const QString &title, const QStringList &lines,
                        const QString &text, const QStringList &qrRows, const QString &footer,
                        const std::function<bool()> &newPage) {
    const QFont small = font(QFontDatabase::GeneralFont, 8), body = font(QFontDatabase::GeneralFont, 10),
                fixed = font(QFontDatabase::FixedFont, 11);
    const qreal foot = QFontMetricsF(small, painter.device()).height(), row = QFontMetricsF(body, painter.device()).height();
    const QRect sheet = page.adjusted(0, 0, 0, footer.isEmpty() ? 0 : -qCeil(foot * 2));

    // The text to type back: fixed width, so that its groups line up. On one
    // page when it can be: split, it has the foot of a page in the midst of a
    // copy of the whole.
    const QStringList code = linesToType(text, QFontMetricsF(fixed, painter.device()), sheet.width());
    const auto type = [&](Pages &pages) {
        for (const QString &line : code)
            pages.text(line, fixed, QTextOption::WrapAtWordBoundaryOrAnywhere);
    };
    Pages endless(painter.device(), QRect(sheet.topLeft(), QSize(sheet.width(), QWIDGETSIZE_MAX)), nullptr, {});
    type(endless);

    // The same way through the sheet to count its pages, then to draw them.
    const auto write = [&](QPainter *on, const std::function<bool()> &turn) {
        Pages pages(painter.device(), sheet, on, turn);
        pages.text(title, font(QFontDatabase::TitleFont, 18, true), QTextOption::WordWrap);
        pages.gap(row / 2);
        for (const QString &line : lines)
            pages.text(line, body, QTextOption::WrapAtWordBoundaryOrAnywhere);
        pages.gap(row);
        pages.together(endless.used());
        type(pages);
        if (!qrRows.isEmpty()) {
            pages.gap(row);
            pages.qr(qrRows);
        }
        return pages.complete() ? pages.count() : 0;
    };
    const int total = write(nullptr, [] { return true; });

    int number = 0;
    const auto start = [&] {
        number++;
        painter.fillRect(page, Qt::white);
        painter.setPen(Qt::black);
        painter.setFont(small);
        if (!footer.isEmpty())
            painter.drawText(page, Qt::AlignHCenter | Qt::AlignBottom, footer.arg(number).arg(total));
    };
    painter.save();
    start();
    const int drawn = write(&painter, [&] {
        if (!newPage || !newPage())
            return false;
        start();
        return true;
    });
    painter.restore();
    return drawn;
}
