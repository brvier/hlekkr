# Hlekkr

Lire `SPEC.md` en entier au début de chaque session : c'est la référence (phases, critères
d'acceptation, règles de travail §0). Décisions prises en cours de route : `docs/DECISIONS.md`.
Construction cryptographique : `docs/CRYPTO.md`, à modifier **avant** le code qu'elle décrit.

## Commandes

- `make check` : `go vet` + `go test ./...` (doit passer avant chaque commit).
- `make sim SEEDS=1000` : banc de simulation multi-nœuds.
- `make fuzz FUZZTIME=30s` : fuzzing court de chaque cible.
- `make build`, `make build-arm64` : binaires Linux (amd64, arm64 sans cgo).
- `make proto` : régénère le code protobuf (`protoc` + `protoc-gen-go`).
- `make android-aar`, `make android-apk` : cœur Go en AAR puis APK de debug.

## Environnement

- Go via mise (1.27.x) ; `gomobile` et `gobind` installés dans le même `bin`.
- Android : `ANDROID_HOME=~/Android/Sdk`, NDK 28.2, Gradle lancé avec
  `JAVA_HOME=/opt/android-studio/jbr` (le JDK système est trop récent pour Gradle).
- Émulateur : AVD `hlekkr`, fichiers dans `~/.config/.android/avd` (`ANDROID_AVD_HOME`).

## Conventions

- Code, identifiants et commentaires en anglais ; documentation utilisateur en français.
- Le nom du projet n'apparaît en dur que dans `core/brand`.
- Cryptographie : bibliothèque standard Go uniquement.
- Jamais de suppression ou d'écrasement de fichier utilisateur hors de la corbeille `.hlekkr/trash/`.
