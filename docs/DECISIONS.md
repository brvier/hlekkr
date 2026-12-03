# Décisions d'architecture

Une entrée par décision non couverte par `SPEC.md` : contexte, choix, alternative écartée.

## D1 — Nom du projet : `hlekkr` (phase 0)

- Contexte : `SPEC.md` utilisait le nom provisoire `syncd`, à garder paramétrable.
- Choix : `hlekkr` (nom du dépôt). Binaires `hlekkrd` et `hlekkrctl`, répertoire réservé
  `.hlekkr/`, schéma `hlekkr://`, service mDNS `_hlekkr._tcp`, socket `hlekkr.sock`, plugin
  `fr.rvier.hlekkr`, application `fr.rvier.hlekkr`. Tous dérivés de constantes de `core/brand`.
- Écarté : `syncd`, trop générique (collision probable avec d'autres outils et services).

## D2 — Pilote SQLite : `github.com/ncruces/go-sqlite3` (phase 0)

- Contexte : il faut un pilote sans cgo pour compiler le binaire du pivot en `linux/arm64` sans
  compilateur croisé (absent de la machine), et qui fonctionne dans l'AAR gomobile.
- Essai (`poc/sqlite`) : `modernc.org/sqlite` v1.64.0 et `github.com/ncruces/go-sqlite3` v0.38.2
  compilent tous deux avec `CGO_ENABLED=0` pour `linux/arm64` et `android/arm64`, et l'AAR
  gomobile (arm64 et x86_64) se construit avec l'un comme avec l'autre.
- À l'exécution sur l'émulateur Android x86_64, `modernc.org/sqlite` tue l'application :
  `SIGSYS` (seccomp), appel système 6 = `lstat`. Sa libc traduite en Go fait ses appels système
  elle-même et utilise des appels interdits aux applications Android sur x86_64. `ncruces`
  passe par le paquet `os` de Go et fonctionne : `ok sqlite=3.54.1`.
- Choix : `github.com/ncruces/go-sqlite3` partout (Linux, pivot, Android), un seul pilote.
  Depuis la v0.38, SQLite y est compilé en WebAssembly puis traduit en Go : pas de moteur
  d'exécution embarqué.
- Écarté : `modernc.org/sqlite` (plantage ci-dessus ; sur un vrai téléphone arm64 l'appel
  `lstat` n'existe pas et le problème ne se poserait sans doute pas, mais l'émulateur deviendrait
  inutilisable pour les tests) ; `github.com/mattn/go-sqlite3` (cgo) ; deux pilotes selon la
  plateforme (deux comportements à tester).

## D3 — gomobile : directive `tool` dans `go.mod` (phase 0)

- Contexte : la version courante de `gomobile bind` exige que `golang.org/x/mobile` figure dans le
  graphe de dépendances du module lié (go.dev/issue/77183).
- Choix : `go get -tool golang.org/x/mobile/cmd/gobind`, ce qui ajoute une directive `tool` à
  `go.mod`. N'affecte pas les binaires Linux.

## D4 — Android : versions de la chaîne de construction (phase 0)

- Choix : Gradle 9.9.3 (wrapper versionné), Android Gradle Plugin 9.5.3 (Kotlin intégré à AGP),
  Kotlin et plugin Compose 2.5.0, Compose BOM 2026.12.00, `compileSdk` 37.2, `targetSdk` 36,
  `minSdk` 30. Gradle tourne avec le JDK fourni par Android Studio (`/opt/android-studio/jbr`,
  JDK 25), le JDK système (27) étant plus récent que ce que Gradle accepte.
- `minSdk` 30 (Android 11) : c'est le niveau où `MANAGE_EXTERNAL_STORAGE` existe ; en dessous, il
  faudrait un second chemin d'accès au stockage pour des appareils de plus de six ans.
- La plateforme `android-37.2` a été installée dans le SDK : les bibliothèques AndroidX actuelles
  l'exigent pour la compilation.

## D5 — Phase 0 vérifiée sur émulateur, pas sur téléphone (phase 0)

- Contexte : aucun téléphone n'était branché pendant la phase 0.
- Choix : l'essai AAR + SQLite tourne sur un émulateur x86_64 (API 36.1, image Play Store, 4 Go
  de RAM : avec les 2 Go par défaut, le noyau invité s'arrête sur « System is deadlocked on
  memory »). C'est suffisant pour valider la chaîne gomobile et le pilote SQLite ; ce n'est pas
  une mesure du comportement en arrière-plan, qui reste à faire sur un appareil réel
  (`SPEC.md` §13).
- Le rendu graphique logiciel de l'émulateur (`-gpu swiftshader`) fait tomber `surfaceflinger`
  peu après le lancement de l'application ; sans lien avec le cœur Go, mais à garder en tête pour
  les captures d'écran.

## D6 — Encodage du protocole : protobuf (phase 0)

- Contexte : `SPEC.md` §9 laisse le choix (protobuf ou équivalent).
- Choix : protobuf (`google.golang.org/protobuf`), code Go généré versionné dans le dépôt pour que
  la compilation ne dépende pas de `protoc`. Décodage robuste et déjà éprouvé par fuzzing, champs
  optionnels pour l'évolution du protocole.
- Écarté : encodage binaire maison (plus de code à fuzzer, aucun gain) ; JSON (blocs en base64,
  +33 %).

## D7 — Plugin Omarchy : `hlekkrctl --json` en sous-processus (phase 0)

- Contexte : les plugins livrés avec Omarchy 4.5 (`panels/dropbox`, `panels/tailscale`) lisent
  l'état d'outils externes par `Process` + `SplitParser` ; aucun n'ouvre de socket.
- Choix : le plugin lance `hlekkrctl --json …` et `hlekkrctl events --json` (une ligne JSON par
  événement). Le QML ne contient aucune logique métier.
- Écarté : client HTTP sur socket Unix en QML, non disponible sans module natif.

## D8 — Versions égales, contenus différents : traités comme concurrents (phase 1)

- Contexte : la résolution d'un conflit enregistre la fusion des vecteurs de versions, sans
  nouvel événement. Le banc de simulation (graine 100886, 4 appareils) a montré que deux
  appareils qui résolvent des conflits à partir de vues partielles différentes peuvent obtenir
  le **même vecteur** pour deux états différents (supprimé sur l'un, présent sur l'autre). Comparés
  au seul vecteur, ils se croyaient à jour et divergeaient pour toujours, sans erreur visible.
- Choix : deux entrées de même vecteur sont considérées comme identiques seulement si tout ce
  qu'elles disent du fichier est identique (encodage canonique sans numéro de séquence). Sinon
  elles sont concurrentes et départagées par la règle habituelle (modification avant
  suppression, date la plus récente, auteur, puis encodage), et le perdant garde sa copie de
  conflit. Exception : une modification locale d'un dossier en réception seule, marquée invalide,
  reste regroupée par vecteur seul.
- Écarté : incrémenter le compteur de l'appareil qui résout un conflit. Chaque appareil
  résolvant le même conflit produirait un vecteur différent, de nouveau concurrent : les
  résolutions se relanceraient sans fin.
- Vérification : test `TestEqualVersionsDifferentContentConverge` (échoue sans la correction),
  graine ajoutée aux non-régressions de `sim/`, 1 000 scénarios standard et 3 000 scénarios
  longs (4 appareils, 400 étapes) sans échec.
