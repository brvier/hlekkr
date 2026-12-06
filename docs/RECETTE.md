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

## Phase 4 — nœud non fiable (2026-12-04)

Même machine, vrais démons (`test/e2e`, `TestUntrustedNodeAcceptance`, 75 s) : `alpha` et `beta`
appareils de confiance, un nœud adopté comme non fiable qui reçoit le dossier `f` (libellé
« Documents » : 5 fichiers dont un de 5 Mio, un répertoire, un lien symbolique, des droits
`0600`), puis `delta`, `epsilon` et `zeta`, appareils neufs.

### Rien de lisible sur le nœud

Après l'envoi initial puis après les échanges relayés, tout le répertoire du nœud (configuration,
état, base SQLite et son journal WAL, blocs, journaux) est parcouru : aucun nom de fichier ou de
répertoire, aucun contenu, ni la cible du lien, ni le libellé du dossier, ni dans les chemins ni
dans les octets. Le banc `sim/` vérifie en plus **tout ce qui est transmis** au nœud (index
scellés, blocs servis, configuration) dans chaque scénario. Résultat : OK.

Ce que le nœud voit, tel que documenté (`docs/NOEUD-NON-FIABLE.md`) : identifiants du dossier
et des appareils, nombre d'entrées, tailles, blocs identiques, horaires.

### Relais entre appareils de confiance qui ne se connectent jamais

`alpha` cesse d'écouter, `beta` n'écoute pas : ils ne peuvent pas se joindre, et le test vérifie
qu'ils ne sont jamais connectés. Un fichier créé sur `alpha` arrive sur `beta`, un fichier créé et
un fichier modifié sur `beta` arrivent sur `alpha`, une suppression sur `alpha` est appliquée sur
`beta` ; les deux arborescences finissent identiques. Résultat : OK.

### Restauration depuis la fiche et le nœud seul

`alpha` produit la fiche (l'avertissement « fiche de secours à imprimer » disparaît), puis
`alpha` et `beta` sont arrêtés. `delta`, neuf, reçoit le fichier de la fiche (la sortie complète
de `hlekkrctl recovery-sheet`, texte et QR code) et un répertoire vide : arborescence identique à
celle d'`alpha`, contenus (SHA-256), droits, lien symbolique et dates de modification compris ;
l'avertissement « restauration en attente » disparaît. Résultat : OK.

Une restauration vers un répertoire non vide est refusée (test du nœud en un seul processus).

### Nœud malveillant

| Attaque | Comment | Résultat |
|---|---|---|
| Bloc altéré | démon compilé avec l'étiquette `malicious_node` (sert ses blocs sans les vérifier), un octet changé dans un bloc chiffré de l'image de 5 Mio ; `epsilon` restaure | erreur « données altérées par un nœud non fiable » ; `image.raw` jamais écrit, les autres fichiers restaurés |
| Entrée altérée | un octet de l'entrée scellée changé dans la base du nœud | détectée, rien d'appliqué |
| Entrées échangées | enveloppes et entrées scellées de deux fichiers croisées | détectées, rien d'appliqué |
| Suppression forgée | enveloppe d'un fichier passée à « supprimé », entrée scellée d'origine | détectée, rien d'appliqué |
| Entrée ancienne rejouée | entrée d'origine d'un fichier modifié depuis, présentée à nouveau | détectée, rien d'appliqué |
| Fausse révocation | `hlekkrctl device remove beta` sur le nœud | ignorée, avertissement chez `alpha`, `beta` toujours là |
| Fausse annonce | le nœud appaire `zeta` et l'annonce au groupe | ignorée, avertissement chez `alpha`, qui ne connaît pas `zeta` |

Les altérations d'entrées sont faites dans la base du nœud arrêté, comme le ferait son
exploitant, avec de nouveaux numéros de séquence pour qu'elles soient envoyées. `alpha` en
détecte au moins cinq ; l'erreur reste affichée ; l'arborescence d'`alpha` est identique avant et
après. Résultat : OK.

### Banc `sim/`

`make sim SEEDS=1000` : 1 000 scénarios sans nœud, puis 333 scénarios par mode avec un nœud non
fiable (`honest` : nœud qui garde une copie ; `relay` : les appareils de confiance ne se joignent
que par lui ; `malicious` : entrées altérées, échangées, rejouées, retenues, suppressions forgées
et blocs altérés en transit). Chaque scénario vérifie la convergence, l'absence de perte, que le
nœud honnête garde l'état courant de chaque fichier, l'absence de clair dans tout ce que le nœud
stocke et reçoit, et que chaque altération injectée a été détectée. 842 altérations injectées,
842 détectées. Résultat : OK.

### Renouvellement de clé

Test du nœud en un seul processus : après `rotate-key`, le nœud reçoit tout de nouveau, scellé
avec la génération 2, puis oublie la première ; l'avertissement « fiche de secours à imprimer »
revient. L'appareil restauré, qui ne rencontre jamais `alpha`, ne reçoit pas la nouvelle clé et
affiche « clé de dossier refusée par un nœud non fiable » : c'est la limite documentée (une clé
ne circule qu'entre appareils de confiance en connexion directe). Non testé avec de vrais démons.

### Limites constatées

- Une clé ne circule qu'entre appareils de confiance directement connectés (ci-dessus).
- Un appareil restauré ne peut pas détecter qu'une version ancienne mais valide lui est présentée
  à la place de la dernière (`SPEC.md` §14, D23).
- L'appareil restauré n'est de confiance que pour le nœud ; il doit être appairé pour rejoindre
  le groupe.
- Un nœud honnête dont le disque altère un bloc refuse de le servir et l'affiche en erreur
  (« bloc chiffré abîmé sur le disque de ce nœud », vérifié par le test du nœud en un seul
  processus). Le bloc n'est pas réparé automatiquement ; côté appareil de confiance, le fichier
  reste à recevoir de ce nœud (non vérifié avec de vrais démons).

### Autres vérifications

`make check` ; tests avec le détecteur de concurrence de `core/` et `cmd/` ; `make fuzz
FUZZTIME=30s` (dix cibles, dont les nouvelles `FuzzUnseal` et `FuzzDecodeSheet`) ; `make e2e`
(7 min 24 s) ; `make build-arm64` ; plugin validé (`omarchy plugin validate`, `qmllint`). Paquet
0.4.0 construit par `makepkg`, tests de `check()` compris.

Défauts trouvés et corrigés pendant la recette :

- la fiche imprimée avec son QR code ne se relisait plus (le décodage prenait les caractères du
  QR code pour la suite du texte) ;
- un bloc abîmé sur le disque du nœud était refusé sans rien signaler : c'est maintenant une
  erreur visible sur le nœud ;
- la fausse annonce par le nœud n'était testée qu'au niveau des règles du groupe : elle l'est
  maintenant avec de vrais démons ;
- le commentaire du test de renouvellement décrivait un comportement faux (corrigé, et la limite
  est maintenant vérifiée).

## Phase 5 — Android, envoi des photos (2026-12-04)

Sans téléphone branché, la recette tourne sur l'émulateur Android 16 (AVD `hlekkr`, x86_64,
4 Go) ; le pivot est un démon de la machine hôte (`hub = true`, port 22350), joint depuis
l'émulateur à l'adresse locale de l'hôte. Les limites de cet émulateur et leurs contournements
sont dans D31. Les « photos » sont des JPEG de 600 Kio déposés dans `DCIM/Camera` puis indexés
par MediaStore, ce que fait l'appareil photo.

### Appairage et dossier de l'appareil photo

- Le pivot affiche un code (`hlekkrctl pair --trust trusted`) ; ouvert comme lien `hlekkr://`
  sur le téléphone, il remplit l'écran d'appairage, et « Rejoindre » appaire les deux appareils
  (« Appairé avec pivot-recette »).
- Onglet Dossiers, « Sauvegarder les photos » avec le pivot coché : dossier
  `photos-x46ncoc`, envoi seul, « Wi-Fi seulement ». Le pivot le voit proposé et l'accepte en
  réception seule (`hlekkrctl folder add photos-x46ncoc … --type receiveonly`).

### Une photo part sans ouvrir l'application

Application arrêtée (processus tué, pas d'arrêt forcé : les tâches planifiées restent), une photo
est prise :

| Réseau | Politique du dossier | Résultat |
|---|---|---|
| Wi-Fi | Wi-Fi seulement | sur le pivot en 6 s, identique ; le système a relancé le processus, service au premier plan autorisé, synchronisation finie en 2 s |
| données mobiles de l'émulateur | Wi-Fi seulement | la tâche attend un réseau non facturé : l'application n'est même pas démarrée ; rien n'arrive en 75 s |
| retour du Wi-Fi | Wi-Fi seulement | sur le pivot 6 s après le retour du Wi-Fi |
| données mobiles de l'émulateur | tout réseau (décoché d'un appui) | sur le pivot en 6 s, identique |

### Application ouverte

- Passage du Wi-Fi aux données mobiles : le téléphone signale « aucun réseau » puis « facturé »,
  se reconnecte une fois ; le pivot remplace aussitôt l'ancienne session, dont la fermeture ne
  lui est jamais parvenue.
- Photo prise sur données mobiles : « En attente du Wi-Fi », « Pas encore sauvegardée », résumé
  « 1 nulle part ailleurs ». Retour du Wi-Fi : sur le pivot en 6 s.

![Dossier de l'appareil photo en attente du Wi-Fi](img/android-attente-wifi.png)
![Toutes les photos sauvegardées](img/android-sauvegardees.png)

### Compteur « sauvegardée sur N appareils »

Exact à chaque étape sur l'émulateur (1 appareil de confiance, puis « Pas encore sauvegardée »
pendant l'attente). Le compte à part des nœuds non fiables, la pagination et le résumé sont
vérifiés par `TestNetworkPolicyAndCopies` (un téléphone, un pivot de confiance, un nœud non
fiable, de vrais cœurs en un processus) ; la liaison gomobile par `mobile.TestCore`.

### Non vérifié

- Une vraie 4G ou 5G jusqu'à l'adresse publique du pivot : le réseau mobile de l'émulateur passe
  par la machine hôte. Le chemin depuis l'extérieur est celui de la phase 3.
- Un téléphone réel : veille profonde (Doze), restrictions propres aux constructeurs, appareil
  photo réel, lecture d'un QR code par la caméra (l'émulateur n'a qu'une scène simulée ; le lien
  `hlekkr://` a servi à la place).
- La batterie (phase 6).

### Défauts trouvés et corrigés pendant la recette

- Le pivot refusait chaque reconnexion d'un téléphone qui venait de changer de réseau, et le
  téléphone rappelait en boucle (D30).
- Une photo dont le transfert avait été interrompu attendait le prochain essai du pivot, jusqu'à
  5 min, au lieu de partir à la reconnexion (D30).
- À la perte du réseau, l'application signalait encore le réseau qui disparaissait (elle
  redemandait le réseau actif au lieu de lire le rappel) : le cœur ne voyait aucun changement.
- Décocher « Wi-Fi seulement » ne changeait ni l'état affiché ni la contrainte de la tâche
  d'arrière-plan avant le redémarrage du dossier (l'état lisait une copie de la configuration) ;
  une tâche armée sous l'ancienne politique est maintenant remplacée au lancement.
- Seul le corps d'une carte de dossier ouvrait son détail, pas son titre.
- `hlekkrctl folder add --device` n'acceptait qu'un identifiant complet, contrairement à l'aide.

### Autres vérifications

`make check` (dont `mobile/strings_test.go` : chaque type de problème a son libellé dans
l'application) ; tests avec le détecteur de concurrence de `core/`, `cmd/` et `mobile/` ;
`make sim SEEDS=1000` ; `make fuzz FUZZTIME=30s` (dix cibles) ; `make e2e` (7 min 06 s, treize
tests) ; `make build-arm64` ; `make android-apk` ; plugin validé (`omarchy plugin validate`).
Nouveaux tests du cœur : `TestNetworkPolicyAndCopies`, `TestRedialAfterSilentDrop`,
`TestReconnectResumesPull`, `TestWiFiBackAfterSilentDrop`, `TestShortSessionsBackOff` et
`mobile.TestCore` ; chacun des quatre derniers échoue sans la correction qu'il couvre.

Un premier seuil de 10 s pour la temporisation du rappel (D30) faisait passer la recette du nœud
non fiable de 75 s à 116 s : abaissé à 2 s, elle reprend 74 s.

## Phase 6 — Android, synchronisation dans les deux sens (2026-12-04)

Même banc qu'en phase 5 : émulateur Android 16 (AVD `hlekkr`), pivot `pivot-recette` sur la
machine hôte. Le pivot partage un dossier `Documents` (envoi et réception) avec le téléphone.

### Accepter un dossier

Le dossier proposé apparaît dans l'onglet État ; « Accepter » ouvre le formulaire :
emplacement `/storage/emulated/0/Documents`, envoi et réception, tout réseau avec 25 Mo au plus
par fichier en données mobiles. Les deux fichiers du pivot sont sur le téléphone à la fin de
l'acceptation.

![Formulaire d'acceptation d'un dossier](img/android-accepter.png)

### Critère : un fichier modifié sur le PC arrive en moins de 20 minutes, écran éteint

Application tuée (processus tué, sans arrêt forcé), écran éteint, téléphone débranché
(`dumpsys battery unplug`), **veille profonde forcée** (`dumpsys deviceidle force-idle deep`),
exemption d'optimisation de batterie accordée ; puis `courses.txt` est modifié sur le pivot.

| Réveil | Fichier | Arrivée | Synchronisation |
|---|---|---|---|
| tâche périodique WorkManager seule | `courses.txt` modifié | **rien en 25 min** | jamais lancée |
| alarme autorisée en veille (D34) | `courses.txt` modifié | 14 min 39 s | 2 s |
| alarme, réveil suivant | `rapport.bin`, 3 Mo, nouveau | 14 min 32 s, identique | 2 s |

Le premier essai a échoué : la tâche était prête mais sa contrainte de délai jamais levée.
WorkManager attend son délai par une alarme qu'Android reporte, en veille profonde, à la
fenêtre de maintenance suivante (`dumpsys alarm` : `*job.delay*` repoussée de 34 min, à 1 h
de l'entrée en veille), malgré l'exemption. D'où l'alarme `setExactAndAllowWhileIdle`, exacte
sans permission supplémentaire grâce à l'exemption (`exactAllowReason=allow-listed`). La tâche
périodique reste pour le redémarrage ; lancée en même temps que l'alarme, elle est sautée
(« another one just ran »).

Le délai est au plus de 15 minutes plus la synchronisation, 7 min 30 s en moyenne.

### Batterie : non mesurée sur 24 h

Le critère demande une consommation mesurée sur 24 h, ce que seul un téléphone réel permet :
l'émulateur ne modélise pas la consommation (`Computed drain: 0`) et ne suspend jamais son
processeur. Indicateurs relevés par `dumpsys batterystats` sur **1 h** dans les conditions
ci-dessus (écran éteint, veille profonde, réception du fichier de 3 Mo comprise) :

| Mesure | Valeur sur 1 h |
|---|---|
| réveils (alarme) | 4 |
| durée des synchronisations | 8,1 s au total (2 s chacune) |
| verrous de réveil | 8,5 s |
| temps processeur de l'application | 1,13 s (916 ms utilisateur, 215 ms système) |
| réseau | 3,02 Mo reçus (le fichier), 111 Ko envoyés |

Extrapolé sur 24 h : 96 réveils, environ 3 min 15 s d'activité et 27 s de processeur. Le
coût réel dépend surtout de la radio (Wi-Fi ou 4G réveillée 96 fois), à mesurer sur un
téléphone.

### Conflit et fichiers en erreur

Téléphone sans réseau : `reunion.md` est modifié sur le téléphone, puis sur le pivot ; le
pivot crée aussi `notes: v2.txt`. Au retour du réseau :

- l'onglet État montre « Conflit » et « Fichier en erreur », avec « Ouvrir le dossier » ;
- le détail du dossier montre les deux versions (46 o, par pivot-recette ; 55 o, par le
  téléphone) et les trois choix ;
- « Garder le fichier » : la copie de conflit va dans la corbeille du téléphone, puis dans
  celle du pivot ; `reunion.md` garde la version du PC des deux côtés.

![Conflit et fichier en erreur](img/android-conflit.png)

`notes: v2.txt` : le stockage partagé d'Android refuse `:`. Le fichier était téléchargé en
entier puis refusé au renommage, avec un message système (« operation not permitted »). Il est
maintenant signalé avant tout téléchargement, avec ce motif (D35) ; vérifié avec
`plan: v3.txt` : aucun fichier temporaire créé.

### Données mobiles

Dossier `Documents` limité à 5 Mo par fichier, téléphone passé en données mobiles ; le pivot
ajoute `petit.bin` (1 Mo) et `gros.bin` (10 Mo), le téléphone `video.bin` (8 Mo).

- `petit.bin` arrive ; `gros.bin` attend : « 1 fichier(s) de plus de 5.0 MB attendent le
  Wi-Fi ». Le pivot ne réclame pas `video.bin` et compte le téléphone « en attente » pour lui.
- Les deux dossiers sont « à jour », pas « en synchronisation » : rien n'y bouge (défaut trouvé
  ici, corrigé, voir D32).
- Réglages, Données mobiles : « 1.1 MB utilisés » (le fichier de 1 Mo et l'en-tête des
  échanges).
- Retour du Wi-Fi : `gros.bin` sur le téléphone et `video.bin` sur le pivot en 6 s,
  identiques.

![Fichier retenu en données mobiles](img/android-limite-mobile.png)

Le plafond mensuel (retenue de tous les dossiers, problème `mobile-data-cap`, levée par le
Wi-Fi ou au mois suivant) est vérifié par `TestMobileDataCap` et `TestMobileDataMonth`, pas
sur l'émulateur : le plus petit plafond proposé est de 500 Mo.

### Non vérifié

- Batterie sur 24 h et téléphone réel : veille profonde déclenchée par le système (immobilité)
  plutôt que forcée, restrictions propres aux constructeurs, radio 4G réelle.
- Notification de transfert pendant une réception en arrière-plan : les transferts de la
  recette durent moins que l'intervalle de 2 s où le cœur est interrogé.
- Le libellé des dates et du mois suit la langue du système (anglaise sur l'émulateur :
  « December 2026 »), alors que l'application est en français.

### Défauts trouvés et corrigés

Sur l'émulateur :

- réception bloquée en veille profonde jusqu'à la fenêtre de maintenance (D34) ;
- dossier « en synchronisation » sans fin quand il ne restait que des fichiers retenus par la
  limite de taille (D32) ;
- fichier au nom refusé par Android téléchargé en entier avant d'échouer, avec un message qui
  n'en disait pas la raison (D35).

Par les tests, pendant le développement :

- l'auteur d'une copie de conflit était parfois l'appareil qui l'avait indexée le premier
  (test instable, D35) ;
- une synchronisation en arrière-plan pouvait durer neuf minutes pour un appareil qui ne prend
  jamais un fichier (D34) ;
- un fichier identique à un bloc local passait la limite de taille sans rien demander, ce qui
  faussait le test (contenus distincts depuis ; le comportement est voulu, D32) ;
- le pivot signalait `stalled` pour des fichiers retenus par la limite du téléphone (D32).

### Autres vérifications

`make check` ; tests avec le détecteur de concurrence de `core/`, `cmd/` et `mobile/` ;
`make sim SEEDS=1000` ; `make fuzz FUZZTIME=30s` (dix cibles) ; `make e2e` (7 min 10 s, treize
tests) ; `make build-arm64` ; `make android-apk` ; plugin validé. Nouveaux tests :
`TestMobileSizeLimit`, `TestMobileDataCap`, `TestMobileDataMonth`,
`TestExchangedIgnoresWhatNoOneTakes`, `TestRefusedNameFailsBeforeDownload`,
`mobile.TestSyncOnceEndsWithoutProgress`, `mobile.TestMobileSettings`, et l'auteur des
versions dans `TestConcurrentEditKeepsBothVersions`. Nouvelle commande `hlekkrctl conflicts
ID`.

## Traversée des pare-feu locaux (D37, 2026-12-05)

Constat de départ : ufw est actif sur Omarchy et ignore les connexions entrantes. Deux portables
ne se joignaient pas sans ouvrir le port 22100, appairage compris.

### Derrière un pare-feu qui ignore toute connexion entrante

`TestFirewallTraversal` fait tourner deux nœuds dans un espace de noms réseau à eux
(`unshare -rn`, sans droits root), sur une interface factice, derrière une règle nftables qui
ignore toute nouvelle connexion TCP entrante (`meta l4proto tcp ct state new drop`, l'équivalent
de la politique d'ufw). Le test vérifie d'abord qu'une connexion ordinaire ne passe pas.

| Étape | Résultat |
|---|---|
| Appairage : B utilise le code de A ; A ne peut pas l'accepter, et le rappelle quand B annonce le code qu'il utilise | appairé en 10 ms |
| Session ordinaire, dossier proposé, accepté, fichier reçu | 2,1 s après l'appairage |
| Coupure de la session, deux fois, avec le couple d'adresses encore en `TIME_WAIT` | reconnecté en 1,3 s puis 0,8 s |

Défauts trouvés par ce test et corrigés :

- la découverte locale n'ouvrait pas sa socket IPv4 sur une machine sans route par défaut
  (`net.ListenMulticastUDP` adhère d'abord au groupe sur l'interface par défaut) ;
- le créateur d'un code rappelait l'adresse IPv6 locale au lien vue par mDNS, quand l'appareil
  qui utilisait le code appelait les adresses du code : les couples d'adresses ne se
  correspondaient pas. L'appareil qui utilise un code appelle désormais aussi les adresses où
  la découverte locale voit le créateur.

### Préambule

`TestPreambleAcceptAndConnect`, `TestPreambleSimultaneousOpen` (16 ouvertures simultanées :
les deux côtés choisissent toujours des rôles opposés, et chacun est client une partie du
temps), `TestPreambleOtherDevice` (un préambule pour un autre appareil, ou faux, n'obtient pas
un octet), `TestPreambleUnexpectedPeerAsServer` (l'appelant que le préambule fait serveur
refuse un autre appareil que celui qu'il a appelé), `FuzzServerRawBytes` (sans préambule
valide, le serveur n'envoie rien).

Le pivot vu de l'extérieur (`TestHubExposure`, à comparer au tableau de la phase 3) :

| Sonde | Résultat |
|---|---|
| Client TLS 1.3 quelconque, sans préambule | aucun octet ; connexion fermée par le pivot |
| Client qui connaît le `DeviceID` du pivot (préambule calculé dans le test d'après `docs/CRYPTO.md` §2), avec un certificat quelconque | 32 octets de préambule, puis la poignée de main ; certificat sans nom ; aucun octet ensuite ; déconnecté après 10 s |
| Le même sans certificat, ou sans le groupe post-quantique | alerte `certificate required`, ou `handshake failure` |
| Requête HTTP | 0 octet |
| `nmap -sV --version-all` | `unknown` (auparavant `ssl/unknown`) ; le balayage prend 5 min, chaque sonde attendant une réponse qui ne vient pas |
| 14 connexions rapides depuis une même adresse | 10 fermées avant toute lecture |

### Autres vérifications

`make check` ; `make e2e` (12 min 41 s, quatorze tests ; `TestHubExposure` passe de quelques
secondes à 5 min 36 s, le temps du balayage nmap) ; `make build-arm64`, compilation Android et
darwin ; plugin validé. Le banc `TestFirewallTraversal` tourne avec `make check` quand
`unshare`, `ip` et `nft` sont là.

## Problèmes partagés dans le groupe (D38, 2026-12-05)

Demande : voir depuis le portable les erreurs des appareils que personne ne surveille.

### Avec de vrais démons

`TestHubProblemsSeenElsewhere` : un pivot dont l'adresse publique pointe vers un port fermé, et un
portable connecté à lui.

| Étape | Résultat |
|---|---|
| Le pivot signale `hub-unreachable` ; le portable s'y connecte | le problème apparaît chez le portable sous le nom du pivot, dans `hlekkrctl status --json` (`source`, `sourceName`, `reported`) et en texte |
| Notification de bureau du portable | « pivot injoignable à son adresse publique (pivot) » |
| `hlekkrctl dismiss hub-unreachable --source pivot` depuis le portable | 0 avertissement effacé : c'est un état du pivot, pas un avertissement, il reste |
| Adresse publique corrigée sur le pivot, redémarré | le problème disparaît chez le portable |

Sortie de `hlekkrctl status` sur le portable :

```
Problèmes (1) :
  [attention] (pivot) pivot injoignable à son adresse publique — localhost:35297: dial tcp [::1]:35297: connect: connection refused
      signalé par pivot (VVHQ-2C) le 2026-12-05 01:44:44
```

### Par les tests du cœur

- `TestProblemsShared` : pivot, portable et téléphone ; le portable et le téléphone se
  connaissent mais ne se joignent jamais. Le téléphone voit l'erreur du portable par le pivot ;
  il efface l'avertissement du portable, la demande passe par le pivot, et l'avertissement
  disparaît partout. Un problème qui porte sur le téléphone n'est pas montré au téléphone. Les
  listes des autres survivent au redémarrage.
- `TestProblemsUntrusted` : le nœud non fiable envoie ses problèmes, relayés au second appareil
  de confiance ; il ne reçoit aucune liste ; une liste qu'il forge pour un autre appareil, et sa
  demande d'effacement, sont ignorées.
- `TestReportOrder` (une liste plus ancienne ou de même date ne remplace pas la plus récente),
  `TestProblemsFromPB` (forme invalide écartée, textes coupés sur une limite de caractère),
  `TestProblemsToPBTruncates` (erreurs d'abord, 200 au plus, le nombre omis en dernier),
  `FuzzProblemsFromPB` (1 min, 840 000 listes) ; panneau (`problems reported by another
  device`), notifications (le même problème sur un autre appareil est une autre notification).

### Défauts trouvés et corrigés

- `hlekkrctl status` faisait suivre l'action « fiche de secours » de `%!(EXTRA …)` : elle n'a pas
  de paramètre, et elle était formatée comme les autres ;
- un problème sans dossier ni appareil s'affichait avec un lieu vide (« … :  — message ») ;
- `docs/PIVOT.md` décrivait encore le pivot d'avant le préambule (D37) : poignée de main offerte
  à tout client TLS, `ssl/unknown` pour nmap.

### Autres vérifications

`make check` ; `make e2e` (13 min 29 s, quinze tests) ; compilation Android ; plugin validé.

## Deux portables réels, version 0.7.0 (2026-12-05)

Le paquet Arch 0.7.0 est installé sur deux portables Omarchy du même réseau Wi-Fi, ufw actif sur
les deux (`systemctl is-active ufw`). Ce sont les deux machines qui ne se joignaient pas en 0.6.0.
Aucune règle de pare-feu n'a été ajoutée, et le profil ufw du paquet n'est pas activé. Les règles
d'ufw elles-mêmes n'ont pas été lues : il faut être root.

| Étape | Résultat |
|---|---|
| `hlekkrctl pair --folder test` sur le premier, `hlekkrctl pair CHAÎNE` sur le second | appairés ; session ouverte dans la même seconde, des deux côtés, entre les adresses IPv6 globales (port 22100 de chaque côté) |
| Dossier proposé, accepté par `folder add` | premier fichier reçu quelques secondes après |
| Ajout, modification, suppression, dans chaque sens | 0,5 à 0,8 s, par sondage toutes les 0,25 s |
| Fichier aléatoire de 5 Mo dans un sous-dossier | même SHA-256 de l'autre côté |
| Corbeille | chaque version remplacée ou supprimée par la synchronisation est dans `.hlekkr/trash/<date UTC>/` du côté qui l'a reçue |
| Fichier illisible (`chmod 000`) sur le second | le premier affiche `[attention] (x13) fichier en erreur : test/illisible.txt — open illisible.txt: permission denied`, puis `signalé par x13 (JAE2-NY)` |
| Fichier redevenu lisible, dossier rescanné | problème disparu du premier en 4,6 s |
| Panneau Omarchy activé (`omarchy plugin enable fr.rvier.hlekkr`) | icône « à jour » dans la barre ; aucune erreur QML dans le journal du shell |

Non vérifié : la notification de bureau du problème venu de l'autre machine. Le serveur de
notifications d'Omarchy ne donne pas d'historique en ligne de commande.

Une seule chose a surpris : la corbeille est horodatée en UTC (`20261205-144723` pour un
événement de 15 h 47 à Paris), comme les copies de conflit, et la documentation ne le disait pas.
Le README le précise désormais.

## Nœud non fiable réel, version 0.7.0 (2026-12-05)

Une VM Ubuntu 24.04 x86_64, sur un autre réseau que les portables, jointe par un VPN. Binaires
0.7.0 identiques à ceux des portables, service utilisateur avec `linger` (`docs/PIVOT.md`).
Côté VM `hlekkrctl join`, côté portable `hlekkrctl adopt CODE --trust untrusted --folder test`.

| Vérification | Résultat |
|---|---|
| Adoption | « adopté, non fiable » ; les deux portables la voient connectée, non fiable |
| Dossier gardé | coffre chiffré de 10 entrées (3 suppressions) et 9 blocs, « aucune clé ici » |
| Délai | un fichier créé sur un portable arrive dans le coffre en 1,3 s |
| Rien en clair | noms de fichiers, textes et libellé du dossier cherchés dans les données de la VM : absents |
| Fiche de secours | le portable affiche « fiche de secours à imprimer », comme prévu |

## Interface Android refaite (D39, 2026-12-05)

Sur l'émulateur (Android 16, téléphone 1080×2400), chaque écran parcouru avant et après :
État, Dossiers, détail d'un dossier, Appareils, Ajouter un appareil, Montrer un code, Réglages,
scanner (caméra simulée, cadre de visée).

| Parcours | Résultat |
|---|---|
| Lien d'appairage ouvert depuis ailleurs, vers une adresse qui ne répond pas (192.0.2.1) | demande de confirmation ; « Connexion à JAE2-NY… » pendant l'attente ; au bout de 30 s, « L'appairage n'a pas abouti », la raison en français, le message du cœur en petit, **Réessayer** et **Scanner un autre code** |
| Montrer un code | code en pleine luminosité, temps restant décompté, lien copiable |
| Dates relatives sur un émulateur en anglais | « Dernier échange hier », plus « Yesterday » |

Non vérifié : la lecture d'un vrai code par la caméra du téléphone. Le premier essai, avant la
refonte, n'avait rien montré de visible ; il est à refaire sur le Pixel 8.

`make check` ; compilation de l'APK ; textes de l'interface tous définis et tous utilisés.

## Fenêtre de gestion du panneau Omarchy (D41, 2026-12-06)

Chaque vue rendue hors écran par Quickshell (`QT_QPA_PLATFORM=offscreen`), avec les composants
d'Omarchy et les vraies données du démon de xps (trois appareils, un dossier, deux dossiers
proposés), puis capturée :

| Vue | Résultat |
|---|---|
| Liste | dossiers avec état, dossiers proposés avec l'appareil qui les propose, appareils avec confiance et dernier contact, entrées « Nouveau dossier » et « Ajouter un appareil » |
| Dossier | chemin, identifiant et type ; Ouvrir, Rescanner, Suspendre, Arrêter la synchronisation ; « Partagé avec » et un bouton par appareil pour retirer le partage |
| Appareil | adresses connues, identifiant copiable, dossiers partagés avec lui, retrait du groupe expliqué |
| Dossier proposé | chemin proposé sous le dossier personnel, « Synchroniser ce dossier ici » |
| Nouveau dossier | avertissement sur les dossiers de même nom, chemin, nom, type, appareils à cocher |
| Ajouter un appareil | confiance, dossiers accordés, code ; chaîne d'un appareil sans écran |

Tests du modèle : partages d'un dossier et d'un appareil, identifiant à suffixe aléatoire et
valide, arguments de `hlekkrctl folder add`, une adoption qui n'accepte qu'une chaîne `join`
(`--socket …`, une chaîne `pair`, du texte en plus : refusés). `omarchy plugin validate`,
`qmllint` (mêmes avertissements que le panneau, dus aux modules d'Omarchy), `make check`.

Non vérifié : la fenêtre dans le shell en marche, au clic. La session de xps était verrouillée,
et Omarchy refuse alors de redémarrer le shell, ce qu'il faut pour qu'il voie les nouveaux
fichiers du plugin.

## Interface en terminal `hlekkrctl ui` (D42, 2026-12-06)

Lancée sur xps contre le vrai démon (trois appareils, un dossier, deux dossiers proposés, un
problème relayé par le téléphone), dans un terminal tmux de 110×30 puis de 80×24, et lue par
capture du terminal :

| Vue | Résultat |
|---|---|
| Liste | problèmes, dossiers avec état, « Nouveau dossier », dossiers proposés avec l'appareil qui les propose, appareils (● connecté, ○ non), « Ajouter un appareil » |
| Problème | titre traduit, appareil qui le signale et depuis quand, message |
| Dossier | état, nombre de fichiers et taille, chemin, identifiant et type, « Partagé avec » et l'état de chaque appareil |
| Appareil | dernier contact et confiance, identifiant entier, adresses connues, dossiers partagés, retrait du groupe expliqué |
| Nouveau dossier | saisie du chemin avec l'avertissement sur les dossiers de même nom |
| Ajouter un appareil | code ou adoption, confiance, dossiers à cocher, explications à la ligne en fenêtre étroite ; annulé par Échap avant tout appel au démon |
| 80×24 | colonne de gauche réduite, coupures par « … », aucune ligne qui déborde |

`q` quitte et rend le terminal ; une entrée qui n'est pas un terminal, ou `--json`, est refusée.
Aucune action n'a été lancée sur le vrai démon : partager, retirer un partage, arrêter, retirer
un appareil (après confirmation, et rien sur Entrée ni sur `n`), créer un dossier, accepter un
dossier proposé, adopter (une chaîne `pair` refusée), fermeture du code dès que l'appareil
apparaît et effacement d'un avertissement sont joués par les tests contre un faux démon qui
enregistre chaque appel. Autres tests : chaque ligne de l'écran fait exactement la largeur du
terminal à toutes les tailles, avec un nom d'appareil contenant des séquences d'échappement et
une marque bidirectionnelle (remplacées par « ? ») et un libellé en caractères larges ; touches
coupées entre deux lectures ; aucune ligne coupée ne commence par « » » ni par « : ».

Non vérifié : par SSH depuis un autre appareil (yacastvm, le Pi), et dans une fenêtre de
terminal à l'écran (seulement tmux, détaché).
