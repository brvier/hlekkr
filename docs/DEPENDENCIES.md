# Dépendances externes

Chaque dépendance hors bibliothèque standard Go est justifiée ici (`SPEC.md` §0.5). Toute la
cryptographie reste dans la bibliothèque standard : aucune dépendance ci-dessous n'en fournit.
Licences des dépendances et avis à reproduire : D15, `NOTICES` (`make notices`) et, pour
l'application, l'écran Réglages, Licences.

## Go

| Module | Utilisé par | Raison | Alternative écartée |
|---|---|---|---|
| `github.com/ncruces/go-sqlite3` | `core/index`, `core/vault` | SQLite sans cgo, fonctionne sur `linux/arm64` et Android, y compris l'émulateur x86_64 (D2) | `modernc.org/sqlite` (tué par seccomp sur Android x86_64), `mattn/go-sqlite3` (cgo) |
| `google.golang.org/protobuf` | `core/protocol` | encodage du protocole (D6) ; `protoc-gen-go` est déclaré comme outil du module | encodage maison |
| `golang.org/x/text` | `core/engine`, `internal/tui` | normalisation NFC des chemins (`SPEC.md` §7) ; largeur des caractères à l'écran du terminal | aucune dans la bibliothèque standard |
| `golang.org/x/sys` | `core/fsys`, inotify, `internal/tui` | appels système absents de `syscall` (`utimensat` sur lien symbolique, inotify, mode brut du terminal) | `syscall` gelé |
| `github.com/BurntSushi/toml` | `core/config` | lecture et écriture de la configuration TOML (`SPEC.md` §11) ; aucune dépendance transitive | `pelletier/go-toml/v2` (équivalent, choix arbitraire) |
| `golang.org/x/mobile` (outil `gobind`) | `mobile/` | exigé par `gomobile bind` (D3) | aucune |
| `golang.org/x/net` | `core/discovery` | `dns/dnsmessage` (paquets mDNS) et `ipv4`/`ipv6` (adhésion aux groupes multicast par interface, interface de réception) ; mêmes auteurs que la bibliothèque standard, qui en vendorise une partie (D12) | `hashicorp/mdns`, `grandcat/zeroconf` (plus larges) ; analyse DNS maison (à fuzzer) |
| `rsc.io/qr` | `core/pairing` | génération des QR codes d'appairage (niveau M) pour le terminal, le panneau (matrice) et le SVG ; aucune dépendance transitive | `skip2/go-qrcode` (plus gros, inactif) ; encodeur maison (Reed-Solomon à réécrire) |

Dépendances transitives notables de `ncruces/go-sqlite3` : `ncruces/go-sqlite3-wasm` (SQLite
traduit en Go), `ncruces/julianday`, `golang.org/x/sys`.

## Android

| Bibliothèque | Raison | Alternative écartée |
|---|---|---|
| AndroidX Compose (BOM), `activity-compose`, Material 3 | interface, imposée par `SPEC.md` §10 | — |
| `lifecycle-runtime-compose` | `LocalLifecycleOwner` pour lier l'aperçu de la caméra à l'écran | — |
| `core-ktx` (avec `androidx.core`) | autorisations et notifications compatibles avec les anciennes versions d'Android (`ContextCompat`, `NotificationManagerCompat`), `toUri()`, `SharedPreferences.edit { }` ; déjà dans l'APK, apporté par Compose, WorkManager et CameraX ; déclaré parce que l'application l'appelle (D44) | — |
| `work-runtime-ktx` (WorkManager) | synchronisation en arrière-plan : déclencheur MediaStore (nouvelle photo ou vidéo), contrainte de réseau (Wi-Fi seulement), service au premier plan pendant un transfert ; seule voie permise par Android pour se réveiller sur un changement de MediaStore sans service permanent | `JobScheduler` direct (même mécanisme, plus de code), service permanent (batterie, refusé par Android 14+) |
| CameraX (`camera-camera2`, `camera-lifecycle`, `camera-view`) | aperçu de la caméra pour lire les QR codes d'appairage et de fiche de secours | API `camera2` directe (plusieurs centaines de lignes) ; ML Kit et l'application de scan de Google (services Google, exclus par `SPEC.md` §10) |
| `com.google.zxing:core` | décodage des QR codes sur les images de CameraX ; pur Java, sans services Google ni dépendance | décodeur maison |

La plateforme fournit le reste : `NsdManager` (découverte locale), `ConnectivityManager`
(réseau facturé ou non), le Keystore (secrets, `docs/CRYPTO.md` §1). Aucune bibliothèque Android
ne fait de cryptographie pour le cœur : TLS, signatures et chiffrement restent dans le cœur Go.
