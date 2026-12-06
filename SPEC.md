# SPEC — outil de synchronisation pair-à-pair Hlekkr

Ce document est la spécification de référence du projet. Il est destiné à être lu par Claude Code
au début de chaque session. Le nom `hlekkr` (ancien nom de travail : `syncd`) est défini en un seul
endroit du code (`core/brand`) ; le garder paramétrable (nom de module, de binaire, de socket).

## 0. Consignes de travail pour Claude Code

1. Travailler **phase par phase** (section 12). Ne pas commencer une phase avant que les critères
   d'acceptation de la précédente soient remplis et que `go test ./...` passe.
2. À la fin de chaque phase : s'arrêter, résumer ce qui est fait, lister les écarts par rapport à
   cette spec, et attendre une validation.
3. **Ne jamais inventer de cryptographie.** Uniquement la bibliothèque standard Go (`crypto/tls`,
   `crypto/mldsa`, `crypto/ed25519`, `crypto/sha256` ; et, pour les nœuds non fiables,
   `crypto/aes`, `crypto/cipher`, `crypto/hkdf`, `crypto/hmac`, `crypto/rand`). Aucune primitive
   maison, aucun mode « dégradé » sans post-quantique. Tout assemblage de primitives est décrit
   dans `docs/CRYPTO.md` **avant** d'être codé.
4. **Vérifier au lieu de supposer** pour tout ce qui bouge vite : version de Go installée et API
   exacte de `crypto/mldsa`, format des plugins du shell Omarchy (lire la doc et les plugins
   installés sur la machine), API Android cible, état de gomobile. En cas d'écart avec cette spec,
   le signaler plutôt que de contourner en silence.
5. Dépendances externes réduites au strict minimum ; chaque ajout doit être justifié dans
   `docs/DEPENDENCIES.md`.
6. Toute décision d'architecture non couverte ici est consignée dans `docs/DECISIONS.md`
   (une entrée courte : contexte, choix, alternative écartée).
7. Priorité absolue : **ne jamais perdre de données utilisateur**. En cas de doute, conserver une
   copie et lever une erreur visible.
8. Code, identifiants et commentaires en anglais ; documentation utilisateur en français.

## 1. Contexte et objectif

Remplacer Syncthing pour un usage personnel par un outil plus simple, plus lisible et chiffré en
post-quantique. Défauts constatés de l'existant : erreurs de synchronisation silencieuses,
appairage laborieux, pas de garantie post-quantique sur l'échange de clés.

Appareils visés :

- machines Linux sous Omarchy (Arch, Hyprland, shell Quickshell) ;
- un nœud pivot toujours allumé à la maison (Raspberry Pi 4, arm64, Linux), joignable depuis
  Internet ;
- téléphones Android, y compris hors du domicile en 4G/5G.

Objectifs :

- synchroniser des dossiers entre appareils appairés, en pair-à-pair, sans serveur tiers ;
- sauvegarder automatiquement les photos et vidéos prises par le téléphone ;
- appairer un appareil en scannant un QR code ;
- pouvoir ajouter un nœud auquel on ne fait pas confiance, qui ne stocke que du chiffré
  (section 14) ;
- rendre **tout état anormal visible** (erreur, conflit, pair absent, fichier en attente).

## 2. Hors périmètre (version 1)

- Traversée de NAT (hole punching), relais tiers, découverte globale.
- Synchronisation différentielle intra-bloc (rsync), déduplication entre fichiers.
- Windows, macOS, iOS.
- Partage avec des tiers, gestion multi-utilisateur, interface web.
- Chiffrement au repos sur les appareils de confiance (les disques sont supposés chiffrés par
  l'OS). Les nœuds non fiables, eux, ne stockent que du chiffré (section 14).
- Publication sur le Play Store (installation directe de l'APK).

## 3. Architecture

```
            +-------------------------- core (Go) --------------------------+
            | identity | transport | protocol | index | engine | discovery |
            +---------------------------------------------------------------+
                 |                    |                         |
        cmd/hlekkrd (démon)  cmd/hlekkrctl (CLI)      mobile/ (gomobile -> AAR)
                 |                                              |
     socket Unix (HTTP+JSON, flux d'événements)        app Android (Kotlin)
                 |
        plugin Quickshell (Omarchy)
```

Un seul cœur Go, partagé par le démon Linux et l'application Android. Aucune logique de
synchronisation n'est dupliquée en Kotlin ou en QML.

### Arborescence du dépôt

```
core/brand/        nom du projet et dérivés (binaires, socket, schéma d'URL, service mDNS)
core/identity/     clés, identifiant d'appareil, stockage des clés
core/transport/    TLS 1.3 hybride, authentification, écoute et connexion
core/protocol/     messages, encodage, machine à états de session
core/index/        base SQLite, vecteurs de versions
core/engine/       scan, comparaison, transfert de blocs, conflits, corbeille
core/discovery/    mDNS local, adresses connues
core/pairing/      jetons, charge utile du QR code
core/vault/        nœuds non fiables : scellement des entrées, chiffrement des blocs, magasin
core/api/          API locale (socket Unix)
cmd/hlekkrd/       démon
cmd/hlekkrctl/     client en ligne de commande
mobile/            liaison gomobile
shell/             plugin Quickshell pour Omarchy
android/           application Android
sim/               banc de simulation multi-nœuds
docs/              DECISIONS.md, DEPENDENCIES.md, PROTOCOL.md, CRYPTO.md
packaging/         unité systemd utilisateur, PKGBUILD
```

## 4. Identité et cryptographie

### Identité d'un appareil

- Une paire Ed25519 et une paire ML-DSA-65, générées au premier lancement.
- `DeviceID = SHA-256(pubEd25519 || pubMLDSA65)`, affiché en base32 par groupes.
- Clés privées : fichier `0600` dans `$XDG_STATE_HOME/hlekkr/` sous Linux ; sous Android, fichier
  privé de l'application chiffré par une clé du Keystore.

### Transport

- TLS 1.3 uniquement, sur TCP.
- `CurvePreferences = [X25519MLKEM768]` et rien d'autre. Un pair qui ne le propose pas est refusé :
  **aucun repli** vers un échange classique.
- Certificat auto-signé Ed25519 de chaque côté, authentification mutuelle. La validation par
  autorité de certification est remplacée par une vérification explicite de l'identité (ci-dessous).

### Authentification de session

Après la poignée de main TLS, chaque pair envoie `Auth` :

- sa clé publique ML-DSA-65 ;
- une signature Ed25519 **et** une signature ML-DSA-65 d'une valeur dérivée du canal
  (`ExportKeyingMaterial`, étiquette propre au projet), avec une chaîne de contexte distincte.

Le pair distant vérifie : clé Ed25519 du certificat TLS + clé ML-DSA reçue => `DeviceID` attendu ;
les deux signatures sont valides ; le `DeviceID` figure dans la liste des appareils appairés (sauf
session d'appairage, section 5). Tout échec ferme la connexion sans message d'erreur détaillé.

### Exigences

- Un test vérifie que la connexion échoue si l'un des deux côtés ne propose que X25519.
- Un test vérifie le rejet d'un `DeviceID` inconnu avant tout message applicatif.
- Fuzzing (`go test -fuzz`) du décodage des messages et de la phase d'authentification.

## 5. Appairage

1. L'appareil A (déjà dans le groupe) génère un jeton aléatoire à usage unique, valable 5 minutes,
   et affiche un QR code.
2. Charge utile : `hlekkr://pair?id=<DeviceID de A>&token=<jeton>&addr=<adresses de A>&hub=<adresse
   publique du pivot>`.
3. L'appareil B scanne, se connecte à A, vérifie que l'identité de A correspond au `DeviceID` du QR
   code, **puis seulement** envoie `PairRequest{token, nom de l'appareil}`.
4. A valide le jeton, enregistre B, lui envoie la liste des appareils du groupe et des dossiers
   proposés par défaut.
5. A annonce B aux autres appareils du groupe. Ceux-ci l'acceptent parce que A est de confiance, et
   émettent un événement visible (« nouvel appareil ajouté par A »).
6. Révocation : retirer un appareil sur n'importe quel membre propage la révocation.

Solution de secours sans caméra (Linux vers Linux) : `hlekkrctl pair <chaîne>` avec la même charge
utile en texte.

### Niveau de confiance

Le jeton porte le niveau de confiance accordé au nouvel appareil : `trusted` par défaut,
`untrusted` pour un nœud non fiable (section 14). Le niveau est choisi sur l'appareil déjà membre
et rappelé dans l'événement d'appairage des deux côtés.

### Appairage d'un appareil sans écran

Un pivot sans écran ni caméra est souvent le seul des deux à être joignable. Le sens est alors
inversé : le nouvel appareil N génère le jeton et affiche la chaîne
`hlekkr://join?id=<DeviceID de N>&token=<jeton>&addr=<adresses de N>`. Un membre A exécute
`hlekkrctl adopt <chaîne>` (ou scanne le QR code), se connecte à N, vérifie que l'identité de N
correspond au `DeviceID`, **puis seulement** envoie le jeton. N n'accepte A que si le jeton est
valide. La suite est identique aux étapes 4 à 6, A tenant le rôle du membre.

### Annonces et révocations signées

`DeviceAnnounce` et `DeviceRevoke` sont des déclarations signées (Ed25519 **et** ML-DSA-65) par un
appareil de confiance. Elles peuvent donc être conservées et relayées par n'importe quel nœud, y
compris non fiable, et sont vérifiées de bout en bout.

- Une déclaration n'est acceptée que si son signataire est un appareil de confiance déjà connu et
  non révoqué.
- Une déclaration émise par un nœud non fiable est ignorée et produit un événement visible.
- Une révocation est définitive : seul un nouvel appairage explicite réintroduit l'appareil.

## 6. Découverte et connectivité

- Réseau local : annonce et recherche mDNS (`_hlekkr._tcp`), connexion directe.
- Hors réseau local : connexion sortante vers l'adresse publique du pivot (nom DNS + port).
- Ordre d'essai : adresses locales connues, mDNS, adresse publique du pivot. Reconnexion avec
  attente exponentielle plafonnée.
- Les appareils mobiles initient. Ils n'écoutent que pendant que l'application tourne, et ne
  s'annoncent que pendant un appairage ou sur un réseau où ils ont trouvé un appareil connu
  (D40) : un ordinateur derrière un pare-feu les appelle alors.
- Pare-feu local (ufw) : aucune règle à ajouter entre appareils d'un même réseau local,
  téléphones et appairage compris (ouverture simultanée, annonces du téléphone,
  `docs/PROTOCOL.md`). Un profil ufw est fourni pour les autres cas (réseau sans multicast).

### Nœud pivot

Même binaire, option `hub = true` :

- écoute sur un port public (IPv6 et IPv4) ;
- pair complet : conserve une copie de tous les dossiers qui lui sont partagés ;
- mise à jour de l'adresse dynamique par une commande externe configurable (`ddns_command`),
  sans fournisseur codé en dur ;
- limitation du nombre de poignées de main par adresse source ;
- cible de compilation `linux/arm64`.

Plusieurs pivots sont possibles. L'option `hub` est indépendante du niveau de confiance : un pivot
non fiable (section 14) relaie des données chiffrées entre des appareils de confiance qui ne se
joignent pas directement.

## 7. Modèle de données

### Appareil

`id` (`DeviceID`), nom, niveau de confiance (`trusted`, `untrusted`), `hub`, adresses connues,
dernier contact, appareil qui l'a introduit.

### Dossier

`id`, `label`, chemin local, type (`sendreceive`, `sendonly`, `receiveonly` ; toujours `vault` sur
un nœud non fiable), liste des appareils, motifs d'exclusion (globs simples), politique réseau
(section 10), clé de dossier et sa génération (section 14).

### Fichier (entrée d'index)

`path` relatif (normalisé NFC, séparateur `/`), `type` (fichier, dossier, lien symbolique),
`size`, `mtime`, `mode`, `deleted`, `version` (vecteur de versions par appareil), `blocks`
(liste de SHA-256 de blocs de taille fixe 1 Mio).

### Stockage

SQLite, une base par dossier, dans le répertoire d'état de l'application (jamais dans le dossier
synchronisé). Préférer un pilote sans cgo si la compilation croisée et gomobile le permettent ;
consigner le choix.

Répertoire réservé dans chaque dossier synchronisé : `.hlekkr/` (corbeille, fichiers temporaires),
toujours exclu de la synchronisation.

## 8. Moteur de synchronisation

- **Détection locale** : inotify (Linux) avec regroupement des événements, plus rescan complet
  périodique (1 h par défaut) et au démarrage. Sous Android : rescan sur déclencheur (section 10).
- **Fichier en cours d'écriture** : ne pas indexer un fichier dont taille ou mtime ont changé
  pendant le hachage ; réessayer plus tard.
- **Échange d'index** : à la connexion, envoi des entrées modifiées depuis le dernier numéro de
  séquence connu du pair ; ensuite, mises à jour incrémentales.
- **Décision** par fichier, en comparant les vecteurs de versions : identique, distant plus récent
  (télécharger), local plus récent (ne rien faire), concurrents (conflit).
- **Téléchargement** : demander les blocs manquants, réutiliser les blocs déjà présents localement,
  écrire dans un fichier temporaire sous `.hlekkr/tmp/`, vérifier chaque bloc et le fichier entier,
  `fsync`, puis renommage atomique. Reprise au bloc près après coupure.
- **Conflit** : la version gagnante (mtime le plus récent, puis `DeviceID`) garde le nom ; la
  perdante est renommée `nom.conflict-<appareil>-<AAAAMMJJ-HHMMSS>.ext` et synchronisée comme un
  fichier normal. Jamais d'écrasement.
- **Suppression** : marqueur `deleted` propagé. Suppression contre modification concurrente : la
  modification gagne.
- **Corbeille** : tout fichier écrasé ou supprimé **par la synchronisation** est déplacé dans
  `.hlekkr/trash/<horodatage>/` ; rétention configurable, 365 jours par défaut.
- **Garde-fous** : refuser d'appliquer une suppression massive (plus de 50 % ou plus de 500
  fichiers d'un dossier en une fois) sans confirmation ; un dossier dont la racine a disparu
  (disque non monté) passe en erreur et ne propage **aucune** suppression. Un fichier marqueur à
  la racine sert de preuve de montage.
- **Sensibilité à la casse et caractères interdits** : un fichier qui ne peut pas être créé sur la
  cible passe en erreur visible, il n'est ni renommé ni ignoré en silence.
- **Nœud non fiable** : mode `vault`, décrit section 14. Le nœud ne scanne rien et ne décide
  rien ; il conserve et retransmet.

## 9. Protocole

Messages préfixés par leur longueur sur le flux TLS, taille maximale bornée. Format d'encodage au
choix (protobuf ou équivalent), à consigner et à documenter dans `docs/PROTOCOL.md`.

Messages : `Auth`, `PairRequest`, `PairResponse`, `ClusterConfig` (appareils et dossiers
partagés), `IndexUpdate`, `SealedIndexUpdate`, `BlockRequest`, `BlockResponse`, `DeviceAnnounce`,
`DeviceRevoke`, `Ping`, `Close`.

Avec un nœud non fiable (section 14), l'index circule par `SealedIndexUpdate` et les blocs
demandés sont des blocs chiffrés. `DeviceAnnounce` et `DeviceRevoke` sont signés (section 5).

Version de protocole négociée dans `Auth` ; version incompatible : fermeture avec erreur visible
côté interface.

## 10. Android

- Kotlin, interface Compose, cœur Go embarqué en AAR via gomobile.
- **Stockage** : le cœur Go a besoin de chemins réels. Demander l'accès à tous les fichiers
  (`MANAGE_EXTERNAL_STORAGE`), acceptable car l'application n'est pas distribuée par le Play Store.
- **Photos** : dossier caméra en `sendonly` par défaut. Une tâche déclenchée par les changements du
  MediaStore lance un rescan et un envoi. Indicateur par photo : « sauvegardée sur N appareils »,
  en distinguant appareils de confiance et nœuds non fiables. Un appareil compte quand il a
  annoncé ce contenu exact, dans cette version ou une plus récente (D26).
- **Arrière-plan** : pas de connexion permanente par défaut. WorkManager avec contrainte réseau ; réveil
  périodique (15 min) pour recevoir, par une alarme autorisée en veille profonde (D34) ; service au premier plan avec notification uniquement pendant
  un transfert actif. Guider l'utilisateur pour l'exemption d'optimisation de batterie. Option
  « Rester connecté », désactivée par défaut (D46) : service au premier plan permanent, en Wi-Fi
  ou toujours, à côté du réveil périodique.
- **Politique réseau par dossier** : `wifi-only`, `any`, ou `any` avec taille maximale par fichier
  en données mobiles, annoncée aux pairs (D32 ; 25 Mo par défaut) ; plafond mensuel optionnel de
  données mobiles (D33). `wifi-only` s'entend « réseau non facturé » ; l'application signale le
  réseau au cœur, qui n'y a pas accès (D25).
- **Appairage** : scan du QR code avec une bibliothèque sans services Google ; affichage d'un QR
  code pour ajouter un autre appareil.
- **Écrans** : état global, dossiers (état, fichiers en attente, erreurs, conflits), appareils
  (dernier contact), appairage, réglages.
- **Fiche de secours** (section 14) : affichage pour impression, et scan pour restaurer.
- **Liaison avec le cœur** : `mobile/` expose le même contrat JSON que l'API locale (section 11)
  et le même flux d'événements ; pas de seconde API.
- Aucun service Google requis (pas de FCM).

## 11. Linux : démon, API locale, panneau

### Démon

- `hlekkrd` en service systemd utilisateur ; configuration TOML dans `$XDG_CONFIG_HOME/hlekkr/`.
- Journalisation structurée vers journald.

### API locale

HTTP + JSON sur socket Unix `$XDG_RUNTIME_DIR/hlekkr.sock` (droits `0600`) :

- `GET /status` : état global (`ok`, `syncing`, `warning`, `error`) ;
- `GET /folders`, `GET /folders/{id}` : état, fichiers en attente, erreurs, conflits ;
- `GET /devices` : connecté ou non, dernier contact, adresse utilisée ;
- `POST /pairing` : crée un jeton pour un niveau de confiance donné et renvoie la charge utile et
  le QR code (SVG ou PNG, et matrice de modules pour le panneau) ;
- `POST /pairing/adopt` : appairage en sens inverse à partir d'une chaîne `join` (section 5) ;
- `POST /folders`, `DELETE /folders/{id}`, `POST /folders/{id}/rescan` ;
- `POST /conflicts/{id}/resolve` : garder l'une, l'autre, ou les deux ;
- `POST /folders/{id}/confirm-deletions` ;
- `POST /folders/{id}/rotate-key` : renouvelle la clé du dossier (section 14) ;
- `POST /recovery-sheet` : produit la fiche de secours ; `POST /restore` : restaure tous les
  dossiers de la fiche à partir d'un nœud non fiable, chacun dans un répertoire vide ;
- `GET /events` : flux d'événements (JSON par ligne).

`hlekkrctl` est un client de cette API ; il sert aussi aux tests. `hlekkrctl ui` en est la
version plein écran, dans un terminal : ce que fait la fenêtre de gestion du panneau, aussi par
SSH sur un appareil sans écran (D42).

### États à signaler (raison d'être du projet)

Chaque condition produit un événement, un état `warning` ou `error`, et une notification de bureau :

- fichier en erreur (permission, nom invalide, espace disque) ;
- conflit créé ;
- appareil non vu depuis N jours (7 par défaut) ;
- dossier dont des fichiers attendent un pair absent depuis plus de N heures ;
- pivot injoignable depuis l'extérieur (auto-test périodique si possible) ;
- suppression massive en attente de confirmation ;
- racine de dossier absente ;
- version de protocole incompatible ;
- altération détectée sur un nœud non fiable (entrée ou bloc invalide) ;
- sur le nœud non fiable lui-même : bloc chiffré abîmé sur son disque (jamais servi) ;
- annonce ou révocation émise par un nœud non fiable (ignorée) ;
- clé de dossier à renouveler après la révocation d'un appareil de confiance ;
- aucune fiche de secours produite alors qu'un dossier est confié à un nœud non fiable.

Les problèmes d'un appareil se voient aussi depuis ses appareils de confiance, qui se les
relaient : un pivot ou un nœud non fiable sans écran est surveillé depuis le portable ou le
téléphone, avec le nom de l'appareil qui signale le problème (`docs/DECISIONS.md` D38).

### Plugin Quickshell (Omarchy)

- Plugin du shell Omarchy, installable par dépôt git. **Lire le format réel des plugins sur la
  machine avant d'écrire quoi que ce soit.**
- Widget de barre : icône à trois états (à jour, en cours, problème) avec compteur de problèmes.
- Panneau : dossiers, appareils, liste des problèmes avec action associée, bouton « Appairer »
  affichant le QR code, ajout d'un dossier.
- Fenêtre de gestion, ouverte depuis le panneau : tout ce que `hlekkrctl` permet sur les
  dossiers et les appareils (partager un dossier avec un appareil ou le lui retirer, créer un
  dossier pour des appareils choisis, arrêter un dossier, retirer un appareil, appairer avec
  des dossiers accordés, adopter un appareil sans écran), sans ligne de commande (D41).
- Respect du thème Omarchy courant. Aucune logique métier en QML : tout passe par l'API locale.
- Le plugin interroge l'API locale par l'intermédiaire de `hlekkrctl --json` lancé en sous-processus,
  comme les plugins fournis avec Omarchy (`panels/dropbox`, `panels/tailscale`).
- `omarchy plugin add` attend `manifest.json` à la racine du dépôt cloné : le contenu de `shell/`
  est publié dans un dépôt dédié. Vérifier avec `omarchy plugin validate`.

## 12. Phases et critères d'acceptation

### Phase 0 — amorçage et levée des risques

Contenu : dépôt, arborescence, `docs/` ; essais jetables de ce qui pourrait bloquer plus tard :
poignée de main TLS hybride seule et `Auth` à double signature, pilote SQLite sans cgo en
`linux/arm64`, AAR gomobile minimal ouvrant une base SQLite sur un téléphone réel.

Acceptation : les trois essais passent, ou le repli retenu est consigné dans `docs/DECISIONS.md`.

### Phase 1 — cœur, deux machines Linux, réseau local

Contenu : identité, transport, protocole, index, moteur, `hlekkrd`, `hlekkrctl`, configuration
manuelle des pairs (pas encore d'appairage par QR code), banc de simulation. Le schéma du
protocole réserve dès cette phase le niveau de confiance et les messages scellés (section 14).

Acceptation :

- deux démons synchronisent un dossier dans les deux sens (création, modification, renommage,
  suppression, sous-dossiers, fichier de 2 Gio, 10 000 petits fichiers) ;
- coupure réseau ou arrêt brutal d'un démon en plein transfert : reprise sans corruption ;
- modification concurrente : les deux versions existent des deux côtés ;
- tests de refus : pas d'hybride, `DeviceID` inconnu ;
- banc `sim/` : 3 nœuds, opérations aléatoires, partitions et arrêts injectés, convergence
  vérifiée et aucun contenu perdu, sur au moins 1 000 scénarios à graine reproductible.

### Phase 2 — appairage et panneau

Contenu : appairage (QR code et chaîne texte, dans les deux sens), niveau de confiance, annonces et
révocations signées, distribution des clés de dossier, mDNS, API locale complète, plugin
Quickshell, unité systemd, PKGBUILD.

Acceptation : appairer deux machines sans éditer de fichier ; chaque état de la section 11 est
provoqué par un test et visible dans `hlekkrctl` et dans le panneau.

### Phase 3 — nœud pivot

Contenu : mode `hub`, écoute publique, `ddns_command`, limitation de débit, compilation arm64,
documentation d'ouverture de port (IPv6 et IPv4), fuzzing de la surface exposée.

Acceptation : un client hors du réseau local synchronise via le pivot ; un balayage de port et un
client TLS quelconque n'obtiennent aucune information au-delà de la poignée de main.

### Phase 4 — nœud non fiable

Contenu : mode `vault`, scellement des entrées, chiffrement des blocs, relais entre appareils de
confiance, fiche de secours et restauration, renouvellement de clé, banc `sim/` étendu.

Acceptation :

- aucun nom ni contenu en clair dans le répertoire d'état d'un nœud non fiable ;
- deux appareils de confiance qui ne se connectent jamais directement convergent via le nœud ;
- restauration complète, identique au bit près, avec la fiche de secours et le nœud seul ;
- un nœud malveillant (bloc ou entrée altérés, entrées échangées ou rejouées, suppression forgée,
  fausse annonce) est détecté, produit une erreur visible et ne modifie aucune donnée ;
- banc `sim/` avec un nœud non fiable honnête et un nœud malveillant, 1 000 scénarios.

### Phase 5 — Android, envoi des photos

Contenu : liaison gomobile, application, appairage par scan, dossier caméra en `sendonly`,
déclencheur MediaStore, politique réseau.

Acceptation : une photo prise en 4G/5G arrive sur le pivot sans ouvrir l'application ; le
compteur « sauvegardée sur N appareils » est exact ; respect de `wifi-only`.

### Phase 6 — Android, synchronisation bidirectionnelle

Contenu : dossiers `sendreceive` et `receiveonly`, réveil périodique, écrans de conflits et
d'erreurs, plafond de données mobiles.

Acceptation : un fichier modifié sur le PC apparaît sur le téléphone en moins de 20 minutes
écran éteint ; consommation de batterie mesurée et consignée sur 24 h.

## 13. Risques connus à garder en tête

- La fiabilité du moteur (pas la cryptographie) est le risque principal : investir dans `sim/`
  avant d'ajouter des fonctions.
- Android : restrictions d'arrière-plan variables selon le constructeur et la version ; mesurer
  sur l'appareil réel, ne pas se fier à l'émulateur.
- Le port public du pivot est l'unique surface d'attaque distante : la garder minimale.
- Projet non audité : ne pas le présenter comme « sûr » dans la documentation, décrire ce qui est
  garanti et ce qui ne l'est pas.
- Le chiffrement destiné aux nœuds non fiables est un assemblage maison de primitives standard :
  c'est la partie qui a le plus besoin d'une relecture extérieure.
- Fiche de secours perdue et plus aucun appareil de confiance : données irrécupérables.
- Pilote SQLite sans cgo et gomobile : compatibilité à établir en phase 0, pas en phase 5.
- Connexion du domicile sans IPv4 publique (CGNAT) : le pivot n'est alors joignable qu'en IPv6.

## 14. Nœuds non fiables

Un nœud non fiable est un appareil du groupe auquel on confie des données sans lui faire
confiance : serveur loué, machine d'un proche, pivot hors du domicile. Il ne stocke et ne voit que
du chiffré, mais reste utile comme sauvegarde hors site et comme relais entre des appareils de
confiance qui ne se joignent pas directement.

### Principe

- La confiance est un attribut de l'appareil (`trusted` ou `untrusted`), fixé à l'appairage
  (section 5) et indépendant de l'option `hub`. Un pivot peut être de confiance (le Raspberry Pi à
  la maison, copie en clair) ou non fiable (copie chiffrée).
- Un nœud non fiable ne reçoit **jamais** de clé de dossier, de nom de fichier ni de contenu en
  clair. Il tient ses dossiers en mode `vault`.
- Il ne peut ni annoncer ni révoquer un appareil, ni créer, modifier ou supprimer un fichier : il
  conserve et retransmet ce que des appareils de confiance ont produit.
- Faire passer un appareil de non fiable à de confiance exige un nouvel appairage, jamais une
  simple mise à jour reçue du réseau.

### Clés

- Une clé de dossier de 256 bits, aléatoire, générée à la création du dossier. Elle est transmise
  aux seuls appareils de confiance, dans `ClusterConfig`, et stockée comme les clés privées
  (section 4).
- Sous-clés distinctes dérivées par HKDF-SHA-256 : noms, métadonnées, données.
- Chaque clé de dossier porte un numéro de génération, visible dans les entrées scellées, pour
  permettre son renouvellement.

### Ce que voit et stocke un nœud non fiable

Pour chaque fichier :

- un identifiant opaque, `HMAC-SHA-256(clé des noms, chemin)`, stable d'une version à l'autre ;
- une entrée scellée : l'entrée d'index complète (section 7) chiffrée en AES-256-GCM ;
- une enveloppe en clair, authentifiée avec l'entrée scellée : identifiant opaque, vecteur de
  versions, génération de clé, hachés et tailles des blocs chiffrés ;
- les blocs chiffrés en AES-256-GCM, adressés par le SHA-256 du chiffré.

La clé d'un bloc est dérivée du haché de son contenu en clair : un même bloc produit le même
chiffré sur tous les appareils de confiance. Seuls les blocs modifiés sont renvoyés, et un
transfert interrompu reprend au bloc près.

Stockage sur le nœud : un magasin de blocs et un index SQLite, sans arborescence de fichiers. Les
blocs qui ne sont plus référencés sont conservés pendant la durée de rétention de la corbeille
(section 8) avant d'être supprimés.

### Lecture depuis un nœud non fiable

Un appareil de confiance vérifie et déchiffre chaque entrée scellée, puis la traite comme une
entrée d'index reçue de l'appareil qui l'a produite : la décision (section 8) est inchangée,
garde-fous compris. Chaque bloc est vérifié deux fois : haché du chiffré, puis haché du clair
après déchiffrement. Toute vérification en échec est une erreur visible, et rien n'est écrit.

### Garanties et limites

Garanti :

- confidentialité des contenus, des noms, de l'arborescence et des dates des fichiers ;
- détection de toute altération, substitution ou fabrication d'une entrée ou d'un bloc ;
- impossibilité pour le nœud de provoquer une suppression ou d'ajouter un appareil.

Non garanti, à documenter tel quel :

- le nœud voit les tailles, le nombre de fichiers, les horaires d'activité, les identifiants des
  appareils et l'égalité de deux blocs ;
- il peut retenir des données ou présenter un état ancien. Un appareil qui connaît déjà une
  version plus récente ne régresse jamais, mais un appareil restauré depuis ce seul nœud ne peut
  pas savoir s'il lui manque les dernières modifications ;
- il peut cesser de répondre ou tout effacer : ce n'est qu'une copie parmi d'autres.

### Fiche de secours

- Document à imprimer (QR code et texte) contenant les clés de dossier et leurs générations.
- Avec la fiche et un nœud non fiable seul, un nouvel appareil restaure l'intégralité des
  dossiers.
- Sans fiche et sans appareil de confiance survivant, les données du nœud sont irrécupérables.
  L'interface le dit clairement et signale tant qu'aucune fiche n'a été produite.

### Révocation d'un appareil de confiance

Un appareil de confiance révoqué connaissait les clés de dossier. Chaque dossier concerné passe en
`warning` jusqu'au renouvellement de sa clé : nouvelle génération, distribution aux appareils de
confiance restants, ré-envoi complet vers les nœuds non fiables, puis suppression de l'ancienne
génération sur ceux-ci. Déclenchement manuel en version 1 ; la fiche de secours est à réimprimer.

### Exigences

- Un test vérifie qu'aucun nom ni contenu en clair n'apparaît dans le répertoire d'état d'un nœud
  non fiable, ni dans ce qui lui est transmis.
- Un test par altération : bloc modifié, entrée modifiée, entrées échangées, entrée ancienne
  rejouée, suppression forgée, annonce ou révocation émise par le nœud.
- Fuzzing du décodage des entrées scellées.
- La construction complète est décrite dans `docs/CRYPTO.md` **avant** d'être codée.
