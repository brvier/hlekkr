#pragma once

#include <QFileSystemWatcher>
#include <QHash>
#include <QObject>
#include <QProcess>
#include <QTimer>

// The window's colors and corners. On Omarchy they are the desktop's: the
// current theme's palette, followed live, and Hyprland's window rounding.
// Elsewhere, the dark palette of the Android app.
class Theme : public QObject {
    Q_OBJECT
    Q_PROPERTY(QString accent READ accent NOTIFY changed)
    Q_PROPERTY(QString accentForeground READ accentForeground NOTIFY changed)
    Q_PROPERTY(QString background READ background NOTIFY changed)
    Q_PROPERTY(QString surface READ surface NOTIFY changed)
    Q_PROPERTY(QString foreground READ foreground NOTIFY changed)
    Q_PROPERTY(QString dim READ dim NOTIFY changed)
    Q_PROPERTY(QString faint READ faint NOTIFY changed)
    Q_PROPERTY(QString rule READ rule NOTIFY changed)
    Q_PROPERTY(QString red READ red NOTIFY changed)
    Q_PROPERTY(QString yellow READ yellow NOTIFY changed)
    Q_PROPERTY(QString green READ green NOTIFY changed)
    Q_PROPERTY(bool dark READ dark NOTIFY changed)
    Q_PROPERTY(int radius READ radius NOTIFY changed)

public:
    // currentDirectory: Omarchy's current theme link (a test passes its own,
    // with a fake hyprctl).
    explicit Theme(const QString &currentDirectory = {}, QObject *parent = nullptr, const QString &hyprctl = {});
    ~Theme() override;

    QString accent() const { return color("accent", "#fabd2f"); }
    QString accentForeground() const;
    QString background() const { return color("background", "#282828"); }
    QString surface() const;
    QString foreground() const { return color("foreground", "#ebdbb2"); }
    // The foreground, lighter and lighter: secondary text, what is switched
    // off, and the lines between things.
    QString dim() const { return faded(0xad); }
    QString faint() const { return faded(0x61); }
    QString rule() const { return faded(0x1f); }
    QString red() const { return color("red", "#fb4934"); }
    QString yellow() const { return color("yellow", "#fabd2f"); }
    QString green() const { return color("green", "#b8bb26"); }
    bool dark() const;
    int radius() const { return m_radius; }

    // The colors of a theme's colors.toml, by name, with its mode.
    static QHash<QString, QString> readColors(const QString &path);

signals:
    void changed();

private:
    QString color(const QString &name, const QString &fallback) const { return m_colors.value(name, fallback); }
    QString faded(int alpha) const;
    void reload();
    void refreshRounding();

    QString m_directory;
    QHash<QString, QString> m_colors;
    QFileSystemWatcher m_watcher;
    QTimer m_debounce;
    QString m_hyprctl;
    int m_radius = 0;
    QProcess m_roundingProcess;
    QTimer m_roundingPoll, m_roundingTimeout;
};
