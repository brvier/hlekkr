# Dépendances externes

Chaque dépendance hors bibliothèque standard Go est justifiée ici (`SPEC.md` §0.5). Toute la
cryptographie reste dans la bibliothèque standard : aucune dépendance ci-dessous n'en fournit.

## Go

| Module | Utilisé par | Raison | Alternative écartée |
|---|---|---|---|
| `github.com/ncruces/go-sqlite3` | `core/index`, `core/vault` | SQLite sans cgo, fonctionne sur `linux/arm64` et Android, y compris l'émulateur x86_64 (D2) | `modernc.org/sqlite` (tué par seccomp sur Android x86_64), `mattn/go-sqlite3` (cgo) |
| `google.golang.org/protobuf` | `core/protocol` | encodage du protocole (D6) ; `protoc-gen-go` est déclaré comme outil du module | encodage maison |
| `golang.org/x/text` | `core/engine` | normalisation NFC des chemins (`SPEC.md` §7) | aucune dans la bibliothèque standard |
| `golang.org/x/sys` | `core/fsys`, inotify | appels système absents de `syscall` (`utimensat` sur lien symbolique, inotify) | `syscall` gelé |
| `github.com/BurntSushi/toml` | `core/config` | lecture et écriture de la configuration TOML (`SPEC.md` §11) ; aucune dépendance transitive | `pelletier/go-toml/v2` (équivalent, choix arbitraire) |
| `golang.org/x/mobile` (outil `gobind`) | `mobile/` | exigé par `gomobile bind` (D3) | aucune |

Dépendances transitives notables de `ncruces/go-sqlite3` : `ncruces/go-sqlite3-wasm` (SQLite
traduit en Go), `ncruces/julianday`, `golang.org/x/sys`.

## Android

| Bibliothèque | Raison |
|---|---|
| AndroidX Compose (BOM), `activity-compose` | interface, imposée par `SPEC.md` §10 |
