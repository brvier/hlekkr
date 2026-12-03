# Recette

Résultats des critères d'acceptation de `SPEC.md` §12, phase par phase : ce qui a été vérifié,
comment, et ce qui ne l'a pas été.

## Phase 1 — cœur, deux machines Linux, réseau local (2026-12-03)

Machine : Linux x86_64, 12 cœurs, Go 1.27.4. Les deux démons tournent sur la même machine et se
parlent par la boucle locale ; aucun test entre deux machines physiques.

| Critère | Vérification | Résultat |
|---|---|---|
| Synchronisation dans les deux sens : création, modification, renommage, suppression, sous-dossiers | `test/e2e` `TestBasicOperations` (binaires réels, `hlekkrctl`), `core/node` `TestTwoNodesSyncBothWays` | OK ; le fichier supprimé est retrouvé dans la corbeille de l'autre côté |
| Fichier de 2 Gio | `make e2e-big` (`TestKill9DuringTransferResumes`) | OK |
| 10 000 petits fichiers | `TestManySmallFiles` | OK : 21 s machine au repos, 44 s à 1 min 47 s sous charge ou avec le détecteur de concurrence |
| Arrêt brutal (`kill -9`) du récepteur en plein transfert | `TestKill9DuringTransferResumes` : arrêt à 513 Mio sur 2 048 Mio | OK : reprise, fichier identique (SHA-256), aucun fichier temporaire restant |
| Coupure réseau en plein transfert | `TestNetworkCutDuringTransferResumes` : proxy TCP coupé à 257 Mio sur 1 024 Mio, rétabli 3 s plus tard | OK : reconnexion automatique, fichier identique |
| Modification concurrente : les deux versions des deux côtés | `TestConcurrentModification`, `core/node` `TestConcurrentEditKeepsBothVersions` | OK ; conflit signalé dans l'état des deux appareils |
| Refus : pas d'hybride | `core/transport` `TestClassicalOnlyRefused` (client et serveur), `TestRefusals` (démon réel) | OK |
| Refus : `DeviceID` inconnu | `TestUnknownDeviceRejectedBeforeAnyMessage` : le serveur n'envoie rien après le rejet (moins de 100 octets, l'alerte TLS) ; `TestRefusals` : événement `device-rejected` | OK |
| Banc `sim/` : 3 nœuds, opérations aléatoires, partitions, arrêts, 1 000 graines | `make sim SEEDS=1000` | OK ; également 3 000 scénarios à 4 nœuds et 400 étapes |
| Fuzzing du décodage et de l'authentification | `make fuzz` : `FuzzReadMessage`, `FuzzVerifyAuth`, `FuzzServerFirstMessage` | OK (passes courtes de 10 à 15 s par cible) |

Défauts trouvés et corrigés pendant la recette :

- deux appareils pouvaient diverger sans erreur quand des résolutions de conflit aboutissaient au
  même vecteur de versions pour deux contenus différents (simulation, graine 100886 ; D8) ;
- un dossier ajouté après l'ouverture de la session n'envoyait jamais son index au pair
  (`core/model` `TestFolderAddedAfterConnection`) ;
- la copie de conflit créée localement n'entrait dans l'index qu'au scan suivant.

Point ouvert (résolu en phase 3, `docs/DECISIONS.md` D19) : lors d'un passage de `TestManySmallFiles` sur une machine très chargée (vérifications,
simulation et fuzzing en parallèle), le récepteur est resté bloqué avec environ 2 700 fichiers à
recevoir pendant 10 minutes. Cause non trouvée ; non reproduit en neuf passages, dont trois dans les
mêmes conditions de charge. En conséquence : l'état signale désormais `stalled` (synchronisation
bloquée) quand un dossier a des éléments à recevoir d'un appareil connecté sans aucun progrès
depuis 10 minutes, et le test de recette relève la pile de toutes les goroutines des démons en cas
d'échec.

Non vérifié en phase 1 : deux machines physiques distinctes sur un vrai réseau local.

## Phase 2 — appairage et panneau (2026-12-03)

Même machine que la phase 1 ; les démons de `test/e2e` sont les binaires réels (construits avec
le détecteur de concurrence), sur la boucle locale sauf la découverte locale, qui passe par
l'interface réseau de la machine.

### Appairer sans éditer de fichier

| Critère | Vérification | Résultat |
|---|---|---|
| Appairage par chaîne, sens `pair`, avec un dossier accordé | `TestPairingBetweenDaemons` : `hlekkrctl pair --folder f` puis `hlekkrctl pair <chaîne>` sur l'autre démon ; le dossier est proposé, ajouté, synchronisé, sa clé reçue (génération 1) | OK |
| Sens `join` (appareil sans caméra) adopté comme non fiable | même test : `hlekkrctl join`, `hlekkrctl adopt <chaîne> --trust untrusted` | OK ; l'adoption avec un dossier est refusée (D9) |
| QR code | terminal (`hlekkrctl pair`), matrice dans le panneau décodée par `zbarimg` depuis la capture, `core/pairing` `TestQRDecodes` | OK |
| Jeton : usage unique, annulation, mauvais jeton, mauvaise identité | `TestPairingBetweenDaemons`, `core/node` `TestPairingRefusals` | OK |
| Annonces : le troisième appareil est connu de tous sans nouvel appairage | `TestPairingBetweenDaemons` (« introduit par » dans `hlekkrctl devices`) | OK |
| Révocations : par un membre de confiance, appliquée partout ; par un appareil non fiable, ignorée et signalée | même test, et `core/node` `TestPairingBothDirections` | OK |
| Découverte locale sans adresse configurée | `TestLocalDiscovery` (mDNS réel), `core/discovery` `TestTwoServices` | OK |

### États de la section 11

Chaque état est provoqué par un test, vérifié dans `hlekkrctl status` (JSON et texte en
français) et dans la notification de bureau reçue (un faux `notify-send` enregistre les appels).

| État | Provoqué par | Résultat |
|---|---|---|
| fichier en erreur | fichier illisible (`TestProblemStates/file-error`) | OK |
| conflit créé | modification des deux côtés (`TestConcurrentModification`) ; résolu par `hlekkrctl resolve --keep both` | OK |
| appareil non vu depuis N jours | dernier contact reculé de 10 jours, l'autre démon arrêté (`waiting-peer-and-stale-device`) | OK ; disparaît au retour de l'appareil |
| fichiers attendant un pair absent | dossier suspendu pendant qu'un changement arrive, puis pair absent (même test) | OK |
| pivot injoignable | — | phase 3 |
| suppression massive en attente | 15 fichiers sur 21 supprimés (`mass-deletion`) ; `confirm-deletions` | OK ; rien supprimé avant confirmation |
| racine de dossier absente | dossier renommé (`root-missing`) | OK ; la racine n'est pas recréée |
| version de protocole incompatible | démon lancé avec `-protocol-range 90-99` (`protocol-incompatible`) | OK |
| altération sur un nœud non fiable | — | phase 4 |
| annonce ou révocation d'un nœud non fiable | l'appareil non fiable révoque un membre (`TestPairingBetweenDaemons`) | OK ; effacée par `hlekkrctl dismiss`, ne revient pas à la reconnexion |
| clé de dossier à renouveler | révocation d'un appareil de confiance qui partageait le dossier | OK ; levée par `hlekkrctl rotate-key` (génération 2) |
| aucune fiche de secours | — | phase 4 |

### Panneau

- `omarchy plugin validate shell/` : OK. `qmllint` (Qt 6.12) : aucun avertissement propre au
  plugin. Tests du modèle JavaScript (`node --test shell/tests/`, dans `make check`) : OK, dont la
  présence d'un libellé pour chaque type de problème du démon.
- Chargé dans le shell Omarchy réel (lien symbolique, `omarchy plugin enable`) : le journal du
  shell montre le plugin chargé et ses appels à `hlekkrctl`.
- Captures (`docs/img/`) : l'écran était en veille pendant la recette, `grim` ne pouvait rien
  capturer. Les captures viennent d'une instance Quickshell séparée en rendu hors écran, qui
  charge le même `Panel.qml` avec les composants du shell installé ; seule la fenêtre surgissante
  (layer shell, indisponible hors écran) est remplacée par un conteneur simple. Les données
  viennent de deux démons de démonstration : problèmes avec leurs actions, dossier proposé,
  appareils, QR code d'appairage (décodé par `zbarimg`), icône de barre avec compteur, état à jour.
- Non vérifié visuellement : la fenêtre surgissante réelle sous la barre, l'animation de l'icône
  pendant une synchronisation, le clavier dans le panneau.

### Paquet

`make dist` puis `makepkg` dans un répertoire temporaire : paquet construit, `check()` (tests)
passé, binaires `0.2.0`, unité `hlekkrd.service` validée par `systemd-analyze --user verify`.
Construit avec `--nodeps` : Go vient de mise, pas d'un paquet pacman. Non installé sur la machine.

### Autres vérifications

`make check`, tests avec le détecteur de concurrence de `core/` et `cmd/`, `make sim SEEDS=1000`
(30 s), `make fuzz FUZZTIME=10s` (six cibles, dont les trois nouvelles : chaîne d'appairage,
déclaration signée, paquet mDNS), `make e2e` (5 min 33 s) : OK.

`make e2e-big` : tout passe (fichier de 2 Gio, `kill -9` et coupure réseau pendant le transfert)
sauf `TestManySmallFiles`, qui reproduit le point ouvert de la phase 1 : après 10 min, le
récepteur a encore 2 434 fichiers à recevoir, connecté, sans erreur. Ce passage écrit sur le
vrai disque (`~/.cache`), alors que `make e2e` écrit dans `/tmp` (en mémoire). Analyse et
correction en phase 3.

Défauts trouvés et corrigés pendant la recette :

- interblocage : appliquer une révocation redémarrait un dossier, dont la reprise de configuration
  repassait par le traitement des déclarations déjà verrouillé ;
- un jeton non fiable accordant des dossiers était accepté (l'erreur de partage n'était que
  journalisée) ;
- un avertissement effacé revenait à chaque reconnexion de l'appareil non fiable (D10) ;
- le message d'une erreur de fichier contenait le chemin absolu du dossier ;
- coût du calcul d'état : `TestManySmallFiles` prenait 258 s avec les notifications contre 124 s
  sans, l'état complet (lecture de tout l'index) étant recalculé chaque seconde. L'état réutilise
  désormais son résumé de l'index tant qu'il n'a pas changé, compte les éléments à recevoir en
  SQL, et les notifications ne le recalculent qu'après des événements : 126 s ;
- propriété `state` du service QML qui masquait celle de `Item` (relevé par `qmllint`).

Non vérifié en phase 2 : appairage entre deux machines physiques (la découverte locale a été
testée sur une seule machine), lecture du QR code par un téléphone (phase 5), installation du
plugin par `omarchy plugin add` depuis un dépôt dédié (non publié : décision de l'auteur, D15).

## Phase 3 — nœud pivot (2026-12-03)

Même machine (x86_64). Le pivot de la recette est le binaire `linux/arm64`, exécuté par
l'émulation `qemu-user` du noyau (`binfmt_misc`), les autres appareils le binaire natif.

### Un client hors du réseau local synchronise via le pivot

`TestHubRelay` : un pivot (`hub = true`, `public_address = "localhost:<port>"`) et deux
appareils qui n'écoutent pas et ne cherchent personne sur le réseau local, comme des téléphones.
Ils sont appairés au pivot « à la maison », puis « partent » : dans leur configuration, les
adresses locales du pivot sont remplacées par une adresse privée qui ne répond pas. Ils joignent
alors le pivot par son adresse publique seule, apprise à l'ouverture de session et gardée dans
leur état, et synchronisent dans les deux sens à travers lui sans jamais se connecter l'un à
l'autre (chacun connaît l'autre par l'annonce du pivot). Le pivot se trouve lui-même à son
adresse publique (« auto-test : réussi »). Résultat : OK.

Limite : tout se passe sur une machine. L'« adresse publique » est un nom qui mène à la boucle
locale ; aucune redirection de port, aucun pare-feu de box, aucun réseau mobile n'est traversé.
Le vrai test (téléphone en 4G vers le Pi de la maison) est celui de la phase 5.

### Ce qu'obtiennent un balayage de port et un client TLS quelconque

| Sonde | Résultat |
|---|---|
| Client TLS 1.3 avec `X25519MLKEM768` et un certificat quelconque (`TestHubExposure`, et `openssl s_client` d'OpenSSL 3.6.5) | poignée de main terminée ; certificat auto-signé au sujet et à l'émetteur vides ; aucun octet ensuite ; déconnecté après 10 s |
| Client TLS sans certificat | alerte `certificate required`, rien d'autre |
| Client TLS sans le groupe post-quantique (X25519 seul) | alerte `handshake failure` (7 octets) |
| Requête HTTP | connexion fermée, 0 octet |
| `nmap -sV --version-all` (7.992) | `ssl/unknown` |
| 14 connexions rapides depuis une même adresse | 10 fermées avant toute poignée de main, comptées dans `refusedConnections` |
| IPv6 (`[::1]`) | le port répond aussi : écoute sur les deux familles |

Fuzzing de la surface exposée : `FuzzServerRawBytes` (nouveau : octets quelconques avant TLS ;
le serveur ne doit ni paniquer ni envoyer son nom, le nom du logiciel ou sa clé ML-DSA),
`FuzzServerFirstMessage`, `FuzzVerifyAuth`, `FuzzReadMessage` : 2 min chacun, sans échec ;
`FuzzAdvertisedAddress` (adresses annoncées par un pair) : 10 s.

### États du pivot

`TestHubProblems` : une adresse publique qui ne mène nulle part produit « pivot injoignable à son
adresse publique », une commande DNS qui échoue « mise à jour du DNS dynamique en échec » avec la
dernière ligne de sa sortie ; visibles dans `hlekkrctl status` et en notification de bureau ; les
deux disparaissent une fois la configuration corrigée. Résultat : OK.

### Compilation arm64

`make build-arm64` : exécutables statiques ELF aarch64, sans cgo. Le démon arm64 passe la recette
du pivot sous émulation. Non vérifié sur un vrai Raspberry Pi.

### Constat IPv4 / IPv6 de la connexion

Vu depuis la machine : une adresse IPv6 globale attribuée par le fournisseur, une adresse IPv4
privée derrière la box. Savoir si la box a une IPv4 publique ou partagée (CGNAT) demande son
interface ou un service extérieur ; ni l'une ni l'autre n'a été consultée (D16). À relever dans
l'interface de la box : adresse IPv4 « WAN » (`docs/PIVOT.md`).

### Point ouvert de la phase 1 : résolu

Reproduit dès le premier essai sur le vrai disque, avec cette fois les journaux et les piles des
démons conservés (le banc garde désormais le répertoire d'un test en échec). Ce n'était pas un
blocage mais une réception très lente : lectures d'état qui monopolisaient l'unique connexion
SQLite, écriture de l'index et `fsync` après chaque fichier. Analyse et corrections : D19.
10 000 petits fichiers sur le disque de la machine : plus de 10 min (échec) → 2 min 01 s en
recette ; dans `/tmp` avec le détecteur de concurrence : 126 s → 84 s.

### Autres vérifications

`make check` ; tests avec le détecteur de concurrence de `core/` et `cmd/` ; `make sim
SEEDS=1000` ; 3 000 scénarios à 4 nœuds et 400 étapes (graines 200000 à 202999) ; `make fuzz
FUZZTIME=10s` (huit cibles) ; `make e2e` (6 min 07 s) et `make e2e-big` (5 min 23 s) : OK.
Paquet 0.3.0 construit par `makepkg`, tests de `check()` compris.

Défauts trouvés et corrigés pendant la recette :

- lecture de la configuration sans verrou au démarrage d'un dossier (`runner.go`), relevée par
  le détecteur de concurrence dès qu'une session modifie la configuration (drapeau `hub` appris) ;
- première version de l'écriture par lots : synchronisation différée d'un répertoire supprimé
  entre-temps (banc `sim/`, graines 201540 et 202518, ajoutées aux régressions) ;
- le certificat TLS portait le nom du logiciel (`CN`), lisible par n'importe quel client.

Vu une fois, non reproduit : pendant un `makepkg` lancé en même temps que le fuzzing (charge
supérieure à 10 sur la machine), `TestConcurrentEditKeepsBothVersions` n'a pas vu ses deux nœuds
connectés en 10 s. Pas d'échec en 240 exécutions ensuite, dont huit processus en parallèle. Le
test relève désormais l'état des deux nœuds en cas d'échec.

Non vérifié en phase 3 : un vrai Raspberry Pi, une vraie ouverture de port sur la box (IPv4 et
IPv6), un client réellement extérieur (4G), la commande DNS dynamique d'un vrai fournisseur.
