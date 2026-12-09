#include "catalog.h"

#include <QDir>
#include <QFile>
#include <QJsonDocument>
#include <QJsonObject>
#include <QLocale>
#include <QRegularExpression>

Catalog::Catalog(const QString &language, const QString &directory, const QString &omarchyFile, QObject *parent)
    : QObject(parent) {
    // The languages the person reads, the first one first: not the region
    // whose dates and numbers they use, which a Mac sets apart.
    const QLocale system = QLocale::system();
    m_language = pick(language, omarchyFile.isEmpty() ? QDir::homePath() + "/.config/omarchy/language" : omarchyFile,
                      system.uiLanguages().value(0, system.name()));
    if (!QFile::exists(directory + "/" + m_language + ".json"))
        m_language = "en";
    for (const QString &code : QStringList{"fr", m_language}) {
        load(directory + "/panel/" + code + ".json");
        load(directory + "/" + code + ".json");
    }
}

QString Catalog::pick(const QString &asked, const QString &omarchyFile, const QString &system) {
    QString code = asked;
    if (code.isEmpty()) {
        QFile file(omarchyFile);
        if (file.open(QIODevice::ReadOnly))
            code = QString::fromUtf8(file.readLine()).trimmed();
    }
    if (code.isEmpty())
        code = system;
    return code.section(QRegularExpression("[-_]"), 0, 0).toLower();
}

void Catalog::load(const QString &path) {
    QFile file(path);
    if (!file.open(QIODevice::ReadOnly))
        return;
    const QJsonObject catalog = QJsonDocument::fromJson(file.readAll()).object();
    for (auto it = catalog.begin(); it != catalog.end(); ++it)
        m_texts.insert(it.key(), it.value());
}

QString Catalog::t(const QString &key) const {
    const QJsonValue text = m_texts.value(key);
    if (text.isString())
        return text.toString();
    if (text.isObject())
        return text.toObject().value("other").toString();
    return key;
}

QString Catalog::n(const QString &key, int count) const {
    const QJsonValue text = m_texts.value(key);
    QString form = key;
    if (text.isString()) {
        form = text.toString();
    } else if (text.isObject()) {
        // French counts zero as one thing ("0 problème"), English does not.
        const bool one = m_language == "fr" ? count <= 1 : count == 1;
        const QJsonObject forms = text.toObject();
        form = forms.value(one ? "one" : "other").toString();
        if (form.isEmpty())
            form = forms.value("other").toString();
    }
    return form.replace("%1", QLocale(m_language).toString(count));
}
