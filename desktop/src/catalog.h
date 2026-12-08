#pragma once

#include <QHash>
#include <QJsonValue>
#include <QObject>

// The window's texts, by key (in a file not named strings.h, which would
// shadow the system's). They are the panel's catalogs (shell/i18n),
// which already name every state, problem and action, with the
// application's own on top. French is the reference: a text missing in
// another language shows in French.
class Catalog : public QObject {
    Q_OBJECT
    Q_PROPERTY(QString language READ language CONSTANT)

public:
    // language: the one asked for on the command line, empty to follow the
    // desktop. omarchyFile is where Omarchy keeps the language picked under
    // Setup > Language (a test passes its own).
    explicit Catalog(const QString &language = {}, const QString &directory = ":/i18n",
                     const QString &omarchyFile = {}, QObject *parent = nullptr);

    QString language() const { return m_language; }

    // The text of a key; the key itself when no catalog has it.
    Q_INVOKABLE QString t(const QString &key) const;
    // A counted text ("%1 problèmes"), in the form the count calls for.
    Q_INVOKABLE QString n(const QString &key, int count) const;

    // The language asked for, else Omarchy's, else the system's: its code
    // without the region ("fr" for "fr_CA").
    static QString pick(const QString &asked, const QString &omarchyFile, const QString &system);

private:
    void load(const QString &path);

    QString m_language;
    QHash<QString, QJsonValue> m_texts;
};
