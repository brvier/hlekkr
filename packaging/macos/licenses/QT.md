# Qt in this application

This application is built with Qt @QT_VERSION@ and carries it: the frameworks, the plugins and
the QML modules in `Contents/Frameworks`, `Contents/PlugIns` and `Contents/Resources/qml` are the
Qt Project's own builds for macOS, as it publishes them.

Qt is the work of The Qt Company Ltd and of other contributors. It is used here under the GNU
Lesser General Public License, version 3 (`LGPL-3.0.txt`), which adds to the GNU General Public
License, version 3 (`GPL-3.0.txt`). The application itself is under the MIT license
(`LICENSE.txt`), with what `THIRD-PARTY.md` names.

- The source code of this version of Qt:
  <https://download.qt.io/archive/qt/@QT_MINOR@/@QT_VERSION@/single/qt-everywhere-src-@QT_VERSION@.tar.xz>
- Qt is linked dynamically. To run the application with another build of Qt, put yours in place
  of the frameworks, plugins and modules named above, then sign the application again:
  `codesign --force --deep --sign - @APP@`.
- Qt holds code of other projects under their own licenses:
  <https://doc.qt.io/qt-6/licenses-used-in-qt.html>. The files of `sbom/` are the Qt Project's
  own account of what each module carried here is made of, with the license of each part.
