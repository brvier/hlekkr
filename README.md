# Hlekkr

Synchronisation de dossiers en pair-à-pair entre vos appareils (Linux, Android), chiffrée en
post-quantique, sans serveur tiers. Projet personnel **non audité** : voir `docs/CRYPTO.md` pour
ce qui est construit et ce qui n'est pas garanti.

- Spécification : [`SPEC.md`](SPEC.md)
- Décisions d'architecture : [`docs/DECISIONS.md`](docs/DECISIONS.md)
- Construction cryptographique : [`docs/CRYPTO.md`](docs/CRYPTO.md)
- Protocole : [`docs/PROTOCOL.md`](docs/PROTOCOL.md)

## État

En cours de développement, phase par phase (`SPEC.md` §12). Phase 1 : synchronisation entre
machines Linux, appareils déclarés à la main (l'appairage par QR code arrive en phase 2).

## Construire

```sh
make build        # bin/hlekkrd, bin/hlekkrctl
make check        # go vet + tests
```

Go 1.27 ou plus récent ; aucune dépendance système (pas de cgo).

## Démarrer

```sh
bin/hlekkrd &                 # démon ; configuration dans ~/.config/hlekkr/config.toml
bin/hlekkrctl id              # identifiant de cet appareil, à donner à l'autre machine
```

Sur chaque machine, déclarer l'autre puis le dossier à partager :

```sh
hlekkrctl device add <ID-DE-L-AUTRE> --name bureau --addr 192.168.1.10:22100
hlekkrctl folder add docs ~/Documents --device <ID-DE-L-AUTRE>
hlekkrctl status
```

Pour écouter sur le réseau, la configuration doit contenir une adresse d'écoute :

```toml
[device]
name = "portable"
listen = ["0.0.0.0:22100"]
```

## Ce qui est garanti

- Rien n'est jamais écrasé ni supprimé sans passer par la corbeille du dossier
  (`.hlekkr/trash/`, conservée un an).
- Un fichier modifié des deux côtés garde les deux versions : la seconde devient
  `nom.conflict-<appareil>-<date>.ext`, sur tous les appareils.
- Un dossier dont le disque n'est pas monté ne propage aucune suppression.
- Plus de 500 suppressions d'un coup (ou plus de la moitié du dossier) attendent
  `hlekkrctl confirm-deletions <dossier>`.
- Toute anomalie est visible dans `hlekkrctl status` : fichier en erreur, conflit, appareil absent,
  fichiers en attente d'un appareil absent, version incompatible.

## Fichiers

| Fichier | Rôle |
|---|---|
| `~/.config/hlekkr/config.toml` | configuration (réécrite par le démon lors des changements par l'API) |
| `~/.local/state/hlekkr/identity.key` | clés de l'appareil (droits `0600`) |
| `~/.local/state/hlekkr/index/<dossier>.db` | index SQLite de chaque dossier |
| `$XDG_RUNTIME_DIR/hlekkr.sock` | API locale (droits `0600`) |
