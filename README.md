# Hlekkr

<img src="docs/img/logo.svg" alt="" width="96" align="right">

Synchronisation de dossiers en pair-à-pair entre vos appareils (Linux, Android), chiffrée en
post-quantique, sans serveur tiers. Projet personnel **non audité** : voir `docs/CRYPTO.md` pour
ce qui est construit et ce qui n'est pas garanti.

- Spécification : [`SPEC.md`](SPEC.md)
- Décisions d'architecture : [`docs/DECISIONS.md`](docs/DECISIONS.md)
- Construction cryptographique : [`docs/CRYPTO.md`](docs/CRYPTO.md)
- Protocole : [`docs/PROTOCOL.md`](docs/PROTOCOL.md)
- API locale : [`docs/API.md`](docs/API.md)
- Recette : [`docs/RECETTE.md`](docs/RECETTE.md)
- Nœud pivot (Raspberry Pi, ouverture de port, DNS dynamique) : [`docs/PIVOT.md`](docs/PIVOT.md)
- Nœud non fiable, fiche de secours, restauration : [`docs/NOEUD-NON-FIABLE.md`](docs/NOEUD-NON-FIABLE.md)
- Application Android : [`docs/ANDROID.md`](docs/ANDROID.md)

## État

Toutes les phases de `SPEC.md` §12 sont construites ; le projet reste **non audité**, et la
recette Android n'a tourné que sur émulateur (`docs/RECETTE.md`). Phase 6 : le téléphone reçoit
aussi (dossiers en envoi et réception ou en réception seule, réveil toutes les 15 minutes, écran
éteint), règle les conflits et montre les fichiers en erreur, et limite les données mobiles
(taille maximale par fichier, plafond mensuel). Déjà là : sauvegarde des photos dès qu'elles
sont prises avec le compte des appareils qui les gardent, nœud non fiable qui garde des copies
chiffrées (fiche de secours, restauration), nœud pivot joignable depuis l'extérieur (Raspberry
Pi, `linux/arm64`), appairage par QR code ou par chaîne, groupe d'appareils avec annonces et
révocations signées, découverte sur le réseau local, traversée des pare-feu locaux (ufw) sans
règle à ajouter, problèmes de chaque appareil visibles depuis les autres (un pivot sans écran
est surveillé depuis le portable), panneau Omarchy, notifications de bureau.

## Construire

```sh
make build        # bin/hlekkrd, bin/hlekkrctl
make build-arm64  # bin/linux-arm64/ : le pivot (Raspberry Pi)
make check        # go vet + tests
```

Go 1.27 ou plus récent ; aucune dépendance système (pas de cgo).

Application Android (SDK et NDK Android, `gomobile`) :

```sh
make android-apk  # android/app/build/outputs/apk/debug/app-debug.apk
```

## Installer (Arch, Omarchy)

```sh
make dist && cp dist/hlekkr-*.tar.gz packaging/arch/ && (cd packaging/arch && makepkg -si)
systemctl --user enable --now hlekkrd
journalctl --user -u hlekkrd -f       # journaux structurés
```

Sans paquet : `make build`, puis `bin/hlekkrd &`. La configuration est créée dans
`~/.config/hlekkr/config.toml` ; par défaut le démon écoute sur le port 22100 de toutes les
interfaces et s'annonce sur le réseau local (mDNS). `listen = []` coupe l'écoute.

Pare-feu : entre ordinateurs d'un même réseau local, aucune règle n'est nécessaire, appairage
compris. Les deux appareils s'appellent au même moment depuis leur port d'écoute, et chaque
pare-feu laisse passer l'appel de l'autre comme la réponse au sien (`docs/PROTOCOL.md`). Un
téléphone du même réseau s'annonce et l'ordinateur l'appelle : rien à ouvrir non plus. Le
paquet fournit un profil ufw pour un réseau qui ne relaie pas le multicast (Wi-Fi invité), par
exemple `sudo ufw allow from 192.168.1.0/24 to any app hlekkr`.

## Appairer deux appareils

Sur un appareil déjà installé, afficher un code (valable 5 minutes, usage unique) en indiquant
les dossiers à partager avec le nouveau venu :

```sh
hlekkrctl folder add docs ~/Documents
hlekkrctl pair --folder docs          # QR code dans le terminal, et la chaîne hlekkr://pair?…
```

Sur le nouvel appareil, scanner le code (Android) ou coller la chaîne :

```sh
hlekkrctl pair 'hlekkr://pair?…'
hlekkrctl status                      # le dossier docs est proposé
hlekkrctl folder add docs ~/Documents
```

Un dossier proposé qu'on ne veut pas sur cet appareil : `hlekkrctl folder ignore docs`. Il n'est
plus proposé, même après un redémarrage ; `hlekkrctl folder add` l'accepte encore.

Un appareil sans écran ni caméra (le Raspberry Pi) affiche sa propre chaîne, qu'un membre
adopte :

```sh
pi$ hlekkrctl join
portable$ hlekkrctl adopt 'hlekkr://join?…' [--trust untrusted]
```

Les autres appareils du groupe apprennent le nouveau venu par une annonce signée ; inutile de
répéter l'appairage. `hlekkrctl device remove <nom>` révoque un appareil chez tous les membres.
Un appareil non fiable ne peut ni ajouter ni révoquer personne ; les dossiers qu'on lui partage,
il les garde chiffrés, sans pouvoir les lire (`docs/NOEUD-NON-FIABLE.md`).

Déclarer un appareil à la main reste possible (`hlekkrctl device add ID --addr hôte:port`).

## Panneau Omarchy

Le dossier `shell/` est un plugin de barre (icône d'état, nombre de problèmes, panneau avec les
actions, appairage par QR code). Son bouton « Gérer les dossiers et les appareils » ouvre une
fenêtre qui fait le reste sans ligne de commande : partager un dossier avec un appareil ou le lui
retirer, créer un dossier pour des appareils choisis, accepter ou ignorer un dossier proposé,
retirer un appareil du groupe, adopter un appareil sans écran.

```sh
ln -s "$PWD/shell" ~/.config/omarchy/plugins/fr.rvier.hlekkr    # ou /usr/share/hlekkr/shell
omarchy plugin enable fr.rvier.hlekkr
```

Après une mise à jour du plugin, `omarchy restart shell` : Omarchy ne voit pas les fichiers
ajoutés à un plugin avant de redémarrer.

![Panneau](docs/img/panneau.png)

## Interface en terminal

`hlekkrctl ui` ouvre la même gestion en plein écran dans un terminal, aussi par SSH sur le pivot
ou un nœud sans écran : dossiers, dossiers proposés, appareils et problèmes à gauche, fiche de
l'élément choisi à droite, touches utiles en bas de l'écran. L'en-tête donne la version du démon ; si
elle diffère de celle de `hlekkrctl` (paquet mis à jour sans redémarrer le démon), il le dit.

| Touche | Action |
|---|---|
| ↑ ↓ (ou j k) | choisir ; Entrée agit sur un problème, un dossier proposé, « Nouveau dossier », « Ajouter un appareil » |
| s, u | dossier : le partager avec des appareils, le retirer à l'un ; appareil : lui partager des dossiers, lui en retirer un |
| p, r | suspendre ou reprendre, rescanner un dossier |
| c, d | résoudre un conflit, appliquer les suppressions en attente |
| x | arrêter un dossier (ses fichiers restent), retirer un appareil du groupe, ignorer un dossier proposé, après confirmation |
| q | quitter |

## Ce qui est garanti

- Rien n'est jamais écrasé ni supprimé sans passer par la corbeille du dossier
  (`.hlekkr/trash/`, conservée un an). Elle a un sous-dossier par date, en heure UTC, comme
  les dates des copies de conflit : `20261205-144723` pour 15 h 47 min 23 s à Paris en hiver.
- Un fichier modifié des deux côtés garde les deux versions : la seconde devient
  `nom.conflict-<appareil>-<date>.ext`, sur tous les appareils.
- Un dossier dont le disque n'est pas monté ne propage aucune suppression.
- Plus de 500 suppressions d'un coup (ou plus de la moitié du dossier) attendent
  `hlekkrctl confirm-deletions <dossier>`.
- Toute anomalie est visible dans `hlekkrctl status` et le panneau, avec la commande qui la
  résout, et fait l'objet d'une notification de bureau : fichier en erreur, conflit, appareil
  absent, fichiers en attente d'un appareil absent, version incompatible, déclaration d'un
  appareil non fiable, clé de dossier à renouveler, pivot injoignable à son adresse publique,
  échec du DNS dynamique, données altérées par un nœud non fiable, fiche de secours à imprimer
  (`docs/API.md`).
- Un nœud non fiable ne voit ni les noms ni les contenus ; tout ce qu'il renvoie est vérifié
  avant d'être utilisé.
- `hlekkrctl conflicts <dossier>` montre les deux versions de chaque conflit (taille, date,
  appareil) ; un conflit se résout par `hlekkrctl resolve <dossier> <copie> --keep
  original|conflict|both`, ou dans l'application Android ; ce qui est écarté va dans la
  corbeille.

## Fichiers

| Fichier | Rôle |
|---|---|
| `~/.config/hlekkr/config.toml` | configuration (réécrite par le démon lors des changements par l'API) |
| `~/.local/state/hlekkr/identity.key` | clés de l'appareil (droits `0600`) |
| `~/.local/state/hlekkr/folder-keys` | clés des dossiers (droits `0600`) |
| `~/.local/state/hlekkr/group.json` | clés publiques, annonces et révocations du groupe |
| `~/.local/state/hlekkr/index/<dossier>.db` | index SQLite de chaque dossier (entrées scellées sur un nœud non fiable) |
| `~/.local/state/hlekkr/vault/<dossier>/` | blocs chiffrés d'un coffre (nœud non fiable) |
| `~/.local/state/hlekkr/recovery-pending` | secret d'une restauration en cours, effacé quand les nœuds l'ont acceptée |
| `$XDG_RUNTIME_DIR/hlekkr.sock` | API locale (droits `0600`) |

## Licence

MIT : voir [`LICENSE`](LICENSE). Les composants tiers contenus dans les binaires gardent leur
licence : [`NOTICES`](NOTICES) pour les modules Go (`make notices`), l'écran Réglages, Licences
de l'application pour les bibliothèques Android.
