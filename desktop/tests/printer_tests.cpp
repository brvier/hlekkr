#include <QFontDatabase>
#include <QPagedPaintDevice>
#include <QPaintEngine>
#include <QPainter>
#include <QPrinter>
#include <QProcess>
#include <QRandomGenerator>
#include <QStandardPaths>
#include <QTemporaryDir>
#include <QtTest>

#include "printer.h"
#include "suites.h"

namespace {

// Paper that remembers what is put on it, page by page: the text with its
// place, and the dark squares. 600 dots per inch, A4.
class Paper : public QPaintDevice {
public:
    struct Text {
        QString text, family;
        QRectF place;
        qreal points;
    };
    struct Page {
        QList<Text> texts;
        QList<QRectF> squares;
    };

    QList<Page> pages = {{}};

    // sheet is what a printer leaves inside margins of 20 mm.
    static QRect sheet() { return QRect(0, 0, dots(170), dots(257)); }
    static int dots(qreal millimeters) { return qRound(millimeters / 25.4 * 600); }

    QPaintEngine *paintEngine() const override { return &m_engine; }

    // written is all that is written in one font family, without its blanks.
    QString written(const QString &family) const {
        QString all;
        for (const Page &page : pages)
            for (const Text &text : page.texts)
                if (text.family == family)
                    all += text.text;
        return all.remove(QRegularExpression("\\s"));
    }

protected:
    int metric(PaintDeviceMetric metric) const override {
        switch (metric) {
        case PdmWidth: return sheet().width();
        case PdmHeight: return sheet().height();
        case PdmWidthMM: return 170;
        case PdmHeightMM: return 257;
        case PdmDpiX: case PdmDpiY: case PdmPhysicalDpiX: case PdmPhysicalDpiY: return 600;
        case PdmDepth: return 32;
        case PdmNumColors: return INT_MAX;
        default: return QPaintDevice::metric(metric);
        }
    }

private:
    class Engine : public QPaintEngine {
    public:
        explicit Engine(Paper *paper) : QPaintEngine(AllFeatures), m_paper(paper) {}
        bool begin(QPaintDevice *) override { return true; }
        bool end() override { return true; }
        Type type() const override { return User; }
        void drawPixmap(const QRectF &, const QPixmap &, const QRectF &) override {}
        void updateState(const QPaintEngineState &state) override {
            if (state.state() & DirtyBrush)
                m_dark = state.brush().style() == Qt::SolidPattern && state.brush().color() == QColor(Qt::black);
        }
        void drawRects(const QRectF *rects, int count) override {
            for (int i = 0; i < count && m_dark; i++)
                m_paper->pages.last().squares << rects[i];
        }
        void drawTextItem(const QPointF &at, const QTextItem &item) override {
            m_paper->pages.last().texts << Text{item.text(), item.font().family(),
                QRectF(at.x(), at.y() - item.ascent(), item.width(), item.ascent() + item.descent()), item.font().pointSizeF()};
        }

    private:
        Paper *m_paper;
        bool m_dark = false;
    };
    mutable Engine m_engine{this};
};

// A sheet as long as asked: made up, the same at each run.
QString longSheet(int characters) {
    QRandomGenerator random(1);
    QString body;
    while (body.size() < characters)
        body += QChar(u"ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"[random.bounded(32)]);
    return "HLEKKR-RECOVERY-V1:" + body;
}

// As Model.sheetLayout lays it out: eight groups of six per line.
QString layout(const QString &sheet) {
    const int prefix = sheet.indexOf(':') + 1;
    QStringList lines{sheet.left(prefix)}, groups;
    for (int i = prefix; i < sheet.size(); i += 6)
        groups << sheet.mid(i, 6);
    for (int i = 0; i < groups.size(); i += 8)
        lines << groups.mid(i, 8).join(' ');
    return lines.join('\n');
}

QStringList matrix(int size) {
    QRandomGenerator random(2);
    QStringList rows;
    for (int row = 0; row < size; row++) {
        rows << QString();
        for (int column = 0; column < size; column++)
            rows.last() += random.bounded(2) ? '1' : '0';
    }
    return rows;
}

// What stands above the text: the folders to name.
QStringList heading(int count = 30) {
    QStringList folders;
    for (int i = 1; i <= count; i++)
        folders << QStringLiteral("Dossier numéro %1").arg(i);
    return {"Créée le 28/12/2026 10:00", "Dossiers : " + folders.join(", "), "Nœuds non fiables : coffre", "", "À garder."};
}

const QString footer = QStringLiteral("Fiche de secours du 28/12/2026, page %1 sur %2.");

// The lines of the text to type back, page by page.
QList<QStringList> linesToType(const Paper &paper) {
    const QString fixed = QFontDatabase::systemFont(QFontDatabase::FixedFont).family();
    QList<QStringList> pages;
    for (const Paper::Page &page : paper.pages) {
        QMap<int, QString> lines; // by their height on the page
        for (const Paper::Text &text : page.texts)
            if (text.family == fixed)
                lines[qRound(text.place.top())] += text.text;
        pages << lines.values();
    }
    return pages;
}

} // namespace

class PrinterTests : public QObject {
    Q_OBJECT

private slots:
    // A sheet grows with the folders and with each new key: it takes the
    // pages it needs. One character less and it restores nothing.
    void longSheetTakesSeveralPages_data() {
        QTest::addColumn<int>("characters");
        QTest::addColumn<int>("modules");
        QTest::newRow("a few folders") << 1200 << 97;
        QTest::newRow("just over a page") << 2000 << 129;
        QTest::newRow("largest QR code") << 4200 << 177;
        QTest::newRow("thirty folders, three keys each") << 9000 << 0;
    }
    void longSheetTakesSeveralPages() {
        QFETCH(int, characters);
        QFETCH(int, modules);
        const QString sheet = longSheet(characters);
        const QStringList rows = matrix(modules);
        Paper paper;
        QPainter painter(&paper);
        const int pages = Printer::paintSheet(painter, Paper::sheet(), "Fiche de secours", heading(), layout(sheet), rows, footer, [&paper] {
            paper.pages.append(Paper::Page());
            return true;
        });
        painter.end();
        QCOMPARE(pages, paper.pages.size());
        QCOMPARE(paper.written(QFontDatabase::systemFont(QFontDatabase::FixedFont).family()), sheet);

        int dark = 0;
        for (int number = 1; number <= pages; number++) {
            const Paper::Page &page = paper.pages[number - 1];
            // Whole lines, inside the page, one under the other, in letters
            // that can be read.
            QRectF above;
            for (const Paper::Text &text : page.texts) {
                QVERIFY2(QRectF(Paper::sheet()).adjusted(-1, -1, 1, 1).contains(text.place), qPrintable(text.text));
                QVERIFY(text.points >= 8);
                if (text.family == QFontDatabase::systemFont(QFontDatabase::FixedFont).family()) {
                    QVERIFY(text.points >= 10);
                    QVERIFY2(!above.intersects(text.place.adjusted(0, 1, 0, -1)), qPrintable(text.text));
                    above = text.place;
                }
            }
            // Pages that were mixed up can be put in order again.
            const QString expected = footer.arg(number).arg(pages);
            QString written;
            for (const Paper::Text &text : page.texts)
                written += text.text;
            QVERIFY2(written.contains(expected), qPrintable(written.left(200)));

            // The QR code is on one page, with modules that a phone reads
            // from paper.
            for (const QRectF &square : page.squares) {
                QVERIFY(square.width() >= Paper::dots(0.5) - 1);
                QCOMPARE(square.width(), square.height());
                QVERIFY(QRectF(Paper::sheet()).contains(square));
            }
            QVERIFY(page.squares.isEmpty() || dark == 0);
            dark += page.squares.size();
        }
        QCOMPARE(dark, rows.join("").count('1'));
    }

    // The text to type back starts a page rather than going on to the next one,
    // when it has room there: a copy of the whole has nothing in its midst then.
    void textIsOnOnePage() {
        const QString sheet = longSheet(1900);
        QSet<int> counts;
        for (int folders = 1; folders < 500; folders += 30) {
            Paper paper;
            QPainter painter(&paper);
            const int pages = Printer::paintSheet(painter, Paper::sheet(), "Fiche de secours", heading(folders), layout(sheet), {}, footer, [&paper] {
                paper.pages.append(Paper::Page());
                return true;
            });
            painter.end();
            QCOMPARE(pages, paper.pages.size());
            QCOMPARE(linesToType(paper).last().join("").remove(QRegularExpression("\\s")), sheet);
            counts << pages;
        }
        QVERIFY(counts.contains(1) && counts.contains(2));
    }

    // On narrow paper its lines have fewer groups, as many on each: a line cut
    // in two is harder to type, and to tell from the foot of a page.
    void narrowPaper() {
        const QString sheet = longSheet(3000);
        Paper paper;
        // Without a display, a Mac may give a font whose letters differ in
        // width: how many groups a line holds then depends on the letters.
        const QFontMetricsF fixed(QFontDatabase::systemFont(QFontDatabase::FixedFont), &paper);
        if (!qFuzzyCompare(fixed.horizontalAdvance('W'), fixed.horizontalAdvance('I')))
            QSKIP("no fixed width font here");
        QPainter painter(&paper);
        const QRect a5(0, 0, Paper::dots(108), Paper::dots(170));
        const int pages = Printer::paintSheet(painter, a5, "Fiche de secours", heading(), layout(sheet), {}, footer, [&paper] {
            paper.pages.append(Paper::Page());
            return true;
        });
        painter.end();
        QVERIFY(pages > 2);
        QStringList lines;
        for (const QStringList &page : linesToType(paper))
            lines += page;
        QCOMPARE(lines.join("").remove(QRegularExpression("\\s")), sheet);
        const qsizetype groups = lines[1].simplified().split(' ').size();
        QVERIFY(groups > 4);
        for (int i = 1; i < lines.size() - 1; i++)
            QCOMPARE(lines[i].simplified().split(' ').size(), groups);
    }

    // A page that does not come: the sheet is not said to be printed.
    void missingPageIsAFailure() {
        Paper paper;
        QPainter painter(&paper);
        int asked = 0;
        QCOMPARE(Printer::paintSheet(painter, Paper::sheet(), "Fiche de secours", heading(), layout(longSheet(9000)), {}, footer, [&asked] {
            asked++;
            return false;
        }), 0);
        // Nothing is drawn over the page that is there.
        QCOMPARE(asked, 1);
        const qsizetype texts = paper.pages[0].texts.size();
        QVERIFY(texts < layout(longSheet(9000)).count('\n'));
    }

    // Through Qt's own printer, to a PDF file, read back by another program.
    void pdfReadsBack() {
        const QString reader = QStandardPaths::findExecutable("pdftotext");
        QTemporaryDir dir;
        const QString pdf = dir.filePath("fiche.pdf"), sheet = longSheet(9000);
        QPrinter printer(QPrinter::HighResolution);
        printer.setOutputFormat(QPrinter::PdfFormat);
        printer.setOutputFileName(pdf);
        printer.setPageSize(QPageSize(QPageSize::A4));
        printer.setPageMargins(QMarginsF(20, 20, 20, 20), QPageLayout::Millimeter);
        const int pages = Printer::print(printer, "Fiche de secours", heading(), layout(sheet), matrix(57), footer);
        QVERIFY(pages > 1);
        if (reader.isEmpty())
            QSKIP("no pdftotext to read the file back");
        QProcess process;
        process.start(reader, {"-layout", pdf, "-"});
        QVERIFY(process.waitForFinished());
        QString read = QString::fromUtf8(process.readAllStandardOutput());
        QCOMPARE(read.count('\f'), pages);
        for (int number = 1; number <= pages; number++)
            QVERIFY(read.contains(footer.arg(number).arg(pages)));
        read.remove(QRegularExpression("Fiche de secours du 28/12/2026, page \\d+ sur \\d+\\."));
        QVERIFY(read.remove(QRegularExpression("\\s")).contains(sheet));
    }

    void printerThatFails() {
        QTemporaryDir dir;
        const auto print = [](const QString &file) {
            QPrinter printer(QPrinter::HighResolution);
            printer.setOutputFormat(QPrinter::PdfFormat);
            printer.setOutputFileName(file);
            return Printer::print(printer, "Fiche de secours", heading(), layout(longSheet(400)), matrix(57), footer);
        };
        QCOMPARE(print(dir.filePath("fiche.pdf")), 1);
        QCOMPARE(print(dir.filePath("absent/fiche.pdf")), -1);
#if defined(Q_OS_LINUX)
        // A disk that is full.
        QCOMPARE(print("/dev/full"), -1);
#endif
    }
};

QObject *printerTests() {
    return new PrinterTests;
}

#include "printer_tests.moc"
