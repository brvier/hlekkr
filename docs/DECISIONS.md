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

## D9 — Aucun dossier pour un appareil non fiable avant la phase 4 (phase 2, remplacée par D20)

- Contexte : un appareil non fiable ne doit voir que du chiffré (`SPEC.md` §14) ; le chiffrement
  des index et des blocs n'arrive qu'en phase 4.
- Choix : la validation de la configuration refuse tout dossier partagé avec un appareil non
  fiable (`config.ErrUntrustedShare`), de même qu'un jeton d'appairage non fiable qui partage des
  dossiers. Le modèle ne lui envoie aucun dossier, même si la configuration était modifiée à la
  main. L'appareil peut déjà être appairé, annoncé et révoqué.
- Écarté : partager en clair en attendant (contraire à la spécification).

## D10 — Déclarations du groupe : règles d'acceptation (phase 2)

- Détail : `docs/CRYPTO.md` §4. Résumé : une annonce ou une révocation n'est acceptée que si son
  émetteur est connu, de confiance, et que les deux signatures sont valides. Une annonce ne change
  jamais la confiance d'un appareil déjà connu. Une révocation est définitive face aux annonces
  plus anciennes ; seule une annonce postérieure réintroduit l'appareil.
- Une déclaration d'un appareil non fiable est ignorée et signalée une seule fois : son empreinte
  est mémorisée (256 dernières), sinon chaque reconnexion, qui renvoie toutes les déclarations
  connues, ferait réapparaître l'avertissement effacé.
- `device remove` révoque (déclaration signée transmise au groupe) au lieu d'un simple retrait
  local : un retrait silencieux serait annulé par la prochaine annonce reçue d'un autre membre.
- Le code des déclarations vit dans `core/pairing`, sans dépendance au nœud, pour être testé et
  fuzzé seul.

## D11 — Deux clés pour une même génération : la plus petite gagne (phase 2)

- Contexte : deux appareils qui créent le même dossier avant de s'être parlé créent chacun une
  génération 1.
- Choix : à la réception, la clé la plus petite (ordre des octets) remplace l'autre, partout ; un
  événement `folder-key-conflict` le signale. Sans données chiffrées (avant la phase 4), cela ne
  coûte rien.
- À reprendre en phase 4 : une clé déjà utilisée pour sceller des données sur un nœud non fiable
  ne doit plus être remplacée ; le scellement attendra qu'une seule clé existe dans le groupe.
- **Révisée en phase 4** : toutes les clés reçues sont gardées (format des clés stockées, version
  2, migration automatique de la version 1). La clé **courante**, qui scelle, est celle de plus
  haute génération, puis la plus petite ; toutes ouvrent. Ainsi une entrée scellée avec une clé
  « perdante » reste lisible, et le groupe converge vers la même clé courante sans rien remplacer.
  Attendre une clé unique avant de sceller a été écarté : un appareil seul avec son nœud
  n'aurait jamais scellé.

## D12 — Découverte locale et écoute par défaut (phase 2)

- Choix : mDNS (`_hlekkr._tcp`) écrit avec `golang.org/x/net/dns/dnsmessage`, sockets multicast
  partagés avec avahi. L'instance porte l'identifiant de l'appareil ; l'adresse retenue est la
  source du paquet et le port du SRV : rien dans le paquet ne peut désigner une autre machine.
  L'annonce ne fait que suggérer où joindre un appareil **déjà connu** ; la poignée de main
  vérifie toujours son identité.
- Un appareil n'annonce que s'il écoute sur toutes les interfaces (sinon l'adresse annoncée
  serait injoignable), mais cherche toujours les autres. Sans `listen` dans la configuration, le
  démon écoute sur `:22100` ; `listen = []` coupe l'écoute.
- Une requête est envoyée dès qu'un nouvel appareil est connu (appairage, annonce), sans attendre
  la requête périodique (1 min).
- Écarté : `hashicorp/mdns`, `grandcat/zeroconf` (dépendances plus larges pour quelques
  dizaines de lignes) ; avahi par D-Bus (absent d'Android et du Pi minimal).

## D13 — Chemins de l'API pour les conflits (phase 2)

- `SPEC.md` §11 cite `POST /conflicts/{id}/resolve`. Un conflit n'a pas d'identifiant propre : il
  est désigné par son dossier et le nom de sa copie, qui contient des `/`. La route est donc
  `POST /conflicts/resolve` avec `{"folder", "name", "keep"}` dans le corps.

## D14 — Panneau Omarchy : traductions, commande `overview`, notifications (phase 2)

- Le plugin (`shell/`, identifiant `fr.rvier.hlekkr`) porte ses propres traductions
  (`shell/i18n/en.json`, `fr.json`) par `Commons.Translations`, comme le prévoit le shell : il
  suit la langue choisie dans Omarchy.
- `hlekkrctl --json overview` renvoie état, dossiers et appareils en un appel : un seul processus
  par rafraîchissement. `hlekkrctl --json events --follow` déclenche les rafraîchissements.
- Le nom du projet apparaît, hors de `core/brand`, dans ce qui ne peut pas importer du Go : le
  manifeste et la constante `CLI` du plugin, les fichiers de `packaging/`.
- Notifications de bureau : `notify-send` (option `-notify-command`), pour chaque problème
  présent deux contrôles de suite (1 contrôle toutes les 5 s), afin de taire les états
  transitoires ; et pour les appairages et révocations.
- Journaux : quand `JOURNAL_STREAM` est défini (service systemd), le démon écrit dans journald
  par son protocole natif, un champ par attribut (`FOLDER=`, `DEVICE=`…), sans dépendance.

## D15 — Licence MIT et avis des composants tiers (phase 2, tranchée le 2026-12-04)

- Laissée ouverte en phase 2, puis choisie par l'auteur : MIT, texte dans `LICENSE`.
  `packaging/arch/PKGBUILD` déclare `MIT` et installe le texte dans
  `/usr/share/licenses/hlekkr/` (exigé par Arch pour cette licence) ; le manifeste du plugin
  porte `"license": "MIT"`, comme les plugins livrés avec Omarchy. Le futur dépôt dédié au plugin
  devra reprendre une copie de `LICENSE`.
- Composants contenus dans les binaires (relevé par `go version -m` sur les binaires et sur la
  bibliothèque de l'AAR, et par la résolution des dépendances Gradle de l'APK), tous compatibles
  avec MIT :
  - démon, CLI et cœur Go de l'application : bibliothèque standard et runtime Go,
    `golang.org/x/net`, `x/sys` et `x/text`, `google.golang.org/protobuf` et `rsc.io/qr` (BSD
    3 clauses) ; `BurntSushi/toml`, `ncruces/go-sqlite3` et `ncruces/julianday` (MIT) ;
    `ncruces/go-sqlite3-wasm` (MIT-0, SQLite lui-même étant dans le domaine public) ;
  - application Android seulement : `golang.org/x/mobile` (BSD 3 clauses, code de liaison de
    `gomobile bind`) ; 163 bibliothèques Android (AndroidX, CameraX, Kotlin, kotlinx, ZXing,
    Guava et annotations diverses), toutes sous Apache 2.0, sauf `checker-qual` (MIT) ;
    `camera-core` contient en plus du code de libyuv (BSD 3 clauses), et `jakarta.inject-api`
    fournit un fichier NOTICE, à reproduire selon la licence Apache. Licences vérifiées dans le
    POM de chaque bibliothèque.
  - Les modules `go-cmp`, `x/tools`, `x/mod` et `x/sync` de `go.mod` ne servent qu'aux tests et
    à l'outillage ; l'enveloppe Gradle (Apache 2.0) n'est pas distribuée.
- BSD, MIT et Apache demandent de reproduire leur avis avec une distribution binaire :
  - `NOTICES`, produit par `make notices` (`internal/notices`) à partir des modules réellement
    liés : le texte de licence de chaque module Go, un exemplaire par texte. Un test échoue
    quand il ne suit plus les dépendances. Le paquet l'installe à côté de `LICENSE` ;
  - l'application montre `LICENSE`, `NOTICES` et ses bibliothèques Android (Réglages,
    Licences). La tâche Gradle `Notices` (`android/app/build.gradle.kts`) liste les
    bibliothèques que Gradle résout pour l'APK, et rattache chacune à une licence par une table
    de préfixes ; une bibliothèque absente de la table fait échouer la construction, pour que
    sa licence soit vérifiée avant d'être ajoutée. Les textes viennent des bibliothèques
    elles-mêmes (`android/app/notices/`), sauf celui de libyuv, repris de son dépôt.

## D16 — Pivot : auto-test, preuve extérieure, DNS dynamique (phase 3)

- Auto-test : le pivot se connecte à son adresse publique toutes les 10 min (et après une mise à
  jour DNS réussie) et doit s'y trouver lui-même (`docs/CRYPTO.md` §3). Cela vérifie la
  résolution du nom, l'ouverture du port et que c'est bien lui qui répond.
- Limite : vu de l'intérieur, l'auto-test ne passe pas toujours par le même chemin qu'un client
  extérieur. En IPv6, la connexion à sa propre adresse reste dans la machine et ne traverse pas le
  pare-feu de la box ; en IPv4, elle dépend du « hairpin NAT » de la box. D'où une seconde
  preuve : une session ouverte par un appareil connu depuis une adresse non locale (« dernière
  connexion depuis l'extérieur »). `hub-unreachable` n'apparaît qu'après deux auto-tests ratés
  de suite **et** sans connexion extérieure depuis une heure. Seul un vrai client hors du réseau
  local prouve l'ouverture du port : c'est ce que la recette de la phase 5 vérifiera.
- DNS dynamique : `ddns_command` est passée à `/bin/sh -c` au démarrage puis toutes les
  `ddns_interval` (10 min par défaut), avec 1 min au plus par exécution. Aucun fournisseur n'est
  connu du code ; la commande doit pouvoir être relancée sans effet de bord. Deux échecs de suite
  produisent `ddns-failed`, avec la dernière ligne de sa sortie.
- Écarté : demander à un service extérieur « quelle est mon adresse » ou « mon port est-il
  ouvert » (dépendance à un tiers, fuite de l'usage).

## D17 — Adresses publiques annoncées, ordre et course des connexions (phase 3)

- Un appareil annonce son adresse publique dans chaque `ClusterConfig` ; ses pairs la gardent
  dans leur état, séparée des adresses de la configuration (qui restent celles de l'utilisateur
  et de l'appairage, jamais réécrites).
- Ordre d'essai (`SPEC.md` §6) : adresses IP locales connues (privées, de bouclage, de lien),
  adresses trouvées par mDNS, puis noms et adresses publiques (configurées ou annoncées).
- Les connexions partent dans cet ordre, chacune 300 ms après la précédente ou dès que la
  précédente échoue, et la première qui répond est retenue : un téléphone hors de chez lui ne
  perd pas un délai d'expiration sur l'adresse locale du pivot avant d'essayer l'adresse
  publique. Délai de connexion TCP : 10 s.

## D18 — Limitation des poignées de main (phase 3)

- Avant toute poignée de main, par source (adresse IPv4 ou préfixe IPv6 /64, plus petit bloc
  attribué à un abonné) : crédit de 10 connexions, renouvelé d'une toutes les 2 s, et 4
  poignées de main simultanées au plus ; 128 au total. Au-delà, la connexion est fermée sans un
  octet. La poignée de main et l'authentification d'une connexion entrante disposent de 10 s.
- Les adresses de bouclage et locales sont limitées comme les autres : le trafic légitime d'un
  appareil (une connexion par pair, reprise avec attente exponentielle) reste très en dessous.
- Limite connue : un attaquant disposant de nombreux préfixes /64 (un /48 en contient 65 536)
  peut occuper les 128 places et retarder les vrais clients ; il n'obtient rien d'autre. Le
  compteur `refusedConnections` de `/status` le rend visible.
- Le certificat TLS ne porte plus de nom (`CN` vide) : un client TLS quelconque ne lit pas le
  nom du logiciel dans le certificat.

## D19 — Réception de nombreux petits fichiers : cause du point ouvert de la phase 1 (phase 3)

- Symptôme (phase 1, reproduit par `make e2e-big` en phase 2) : 10 000 petits fichiers, récepteur
  connecté, sans erreur, encore 2 000 à 3 000 fichiers à recevoir après 10 min.
- Cause : ce n'était pas un blocage mais une lenteur, mesurée par un profil (`core/node`
  `TestManySmallFilesProfile`, `HLEKKR_PROFILE_DIR`) :
  - chaque lecture d'état (notifications toutes les secondes pendant une synchronisation,
    panneau, `hlekkrctl`) cherchait, pour la liste « en attente d'un appareil absent », deux
    entrées d'index **par élément à recevoir** : 20 000 requêtes pour 10 000 fichiers, sur
    l'unique connexion SQLite que la réception attendait (65 % du CPU) ;
  - la réception écrivait l'index après chaque fichier (deux transactions, chacune avec son
    `fsync`) et synchronisait deux répertoires par fichier. Dans `/tmp` (mémoire), `fsync` ne
    coûte rien, d'où un test qui passait avec `make e2e` et échouait sur un vrai disque.
- Corrections :
  - la liste d'attente ne lit rien quand tous les appareils du dossier sont connectés, et sinon
    une seule requête limitée aux appareils absents ;
  - l'index est écrit par lots de 100 ; un nom n'est relu qu'après écriture du lot s'il y figure ;
  - ordre de durabilité conservé : contenu du fichier synchronisé, renommage, répertoire
    synchronisé, puis seulement l'index. La synchronisation du répertoire d'un **nouveau** nom
    est regroupée avant l'écriture du lot ; celle d'un nom **remplacé** reste immédiate (sinon,
    après une coupure, le nom manquerait et le scan suivant verrait une suppression).
- Mesures, 10 000 fichiers sur le disque de la machine (btrfs chiffré) : plus de 10 min (échec)
  → 1 min 43 s dans un seul processus, 3 min 12 s en recette avec d'autres tests en parallèle.
  Il reste un `fsync` par fichier, nécessaire avant son renommage.
- Le banc `sim/` (coupures qui perdent ce qui n'est pas synchronisé) a trouvé une erreur dans la
  première version : un répertoire supprimé plus loin dans le même passage ne peut plus être
  synchronisé. Graines 201540 et 202518 ajoutées aux régressions.

## D20 — Le nœud non fiable vu comme un appareil distant (phase 4)

- Détail de la construction : `docs/CRYPTO.md` §6.
- Un dossier ordinaire peut maintenant être partagé avec un appareil non fiable (D9 levée) : le
  lien est alors **scellé** (entrées scellées, blocs chiffrés) au lieu d'être en clair. Le modèle
  distingue trois liens : en clair entre appareils de confiance, scellé entre un appareil de
  confiance et un nœud, aucun entre deux nœuds.
- Sur le nœud, le dossier est un **coffre** (`type = "vault"`, sans chemin) : une base d'entrées
  scellées dans `état/index/<id>.db` et un magasin de blocs chiffrés dans `état/vault/<id>/`.
  Un nœud qui se sait non fiable (annonce du groupe) accepte de lui-même un dossier proposé par un
  appareil de confiance ; il ne peut rien y lire. Retirer un coffre ne supprime ni ses entrées ni
  ses blocs (ce sont peut-être les seules copies restantes).
- Sur un appareil de confiance, les entrées descellées du nœud sont rangées comme les entrées d'un
  appareil distant ordinaire : elles rejoignent la décision normale (versions, conflits,
  suppressions), sans code parallèle. Les identifiants chiffrés des blocs sont gardés à part
  (table `sealed`) pour ne pas changer la comparaison des entrées.
- Écarté : un format d'index séparé pour le nœud côté appareil de confiance (deux chemins de
  décision à maintenir et à tester).

## D21 — Ce que décide le nœud : rien au-delà de la dominance (phase 4)

- Le nœud garde une entrée par identifiant de fichier et n'adopte une version que si elle domine
  strictement la sienne, après avoir reçu tous ses blocs. Une version concurrente ne remplace
  pas la sienne : l'appareil de confiance qui la reçoit voit le conflit et le résout comme
  d'habitude ; sa résolution, qui domine les deux, passe ensuite par le nœud.
- Les blocs qui ne sont plus référencés restent le temps de la corbeille (`trash_retention_days`),
  puis sont supprimés.
- Purge des anciennes clés : demandée par un appareil de confiance seulement quand il n'attend plus
  rien, retrouve toutes ses entrées sur le nœud scellées avec la clé courante, et n'a aucune
  entrée illisible ; une fois par nœud et par clé (`docs/CRYPTO.md` §6.6).

## D22 — Identifiant d'index scellé lié à la clé courante (phase 4)

- L'identifiant d'index qu'un appareil de confiance présente au nœud dérive de son identifiant
  d'index et de la clé courante. Quand la clé change, le nœud voit un nouvel index : il oublie ce
  que l'appareil lui avait envoyé et reçoit tout de nouveau, scellé avec la nouvelle clé. Sans
  cela, un renvoi interrompu laisserait des entrées sous deux clés sans moyen de savoir où il en
  était.
- Dans l'autre sens, l'appareil demande au nœud de renvoyer tout son index (`resend`) après un
  changement de clé, pour lire ce qui lui était illisible.

## D23 — Restauration depuis une fiche de secours (phase 4)

- La fiche contient les clés : qui la lit peut lire les dossiers. Elle ne couvre pas les clés
  créées après elle (avertissement « fiche de secours à imprimer » jusqu'à la suivante).
- L'appareil restauré est de confiance pour le seul nœud qui l'accepte, et n'est annoncé à
  personne : pour qu'il rejoigne le groupe, on l'appaire ensuite normalement. Les deux appareils
  peuvent déjà se synchroniser par le nœud sans se connaître (recette de la phase 4).
- La restauration n'écrit que dans des répertoires vides ou absents (un par dossier, nommé
  d'après son libellé) : jamais par-dessus des fichiers.
- Limite connue : un appareil neuf ne détecte pas une ancienne version valide présentée à la
  place de la dernière (rien à quoi la comparer).

## D24 — Nœud malveillant pour la recette (phase 4)

- Un nœud honnête vérifie l'empreinte de chaque bloc qu'il sert : un bloc altéré sur son disque
  n'atteint jamais un appareil de confiance (le nœud refuse de le servir et l'affiche en erreur,
  `vault-block-corrupt`). Il n'est pas réparé automatiquement : les appareils de confiance ont
  toujours la donnée, mais une restauration depuis ce seul nœud n'aurait pas ce fichier.
- Pour vérifier la détection côté appareil de confiance avec de vrais démons, la recette compile
  un démon avec l'étiquette `malicious_node`, qui sert ses blocs sans vérification ; aucune
  construction de diffusion ne l'utilise.
- Les entrées altérées, échangées, rejouées et la suppression forgée sont produites en modifiant
  la base du nœud arrêté (comme le ferait son exploitant), puis en le redémarrant.
- Le banc `sim/` couvre les mêmes attaques, plus les blocs altérés en transit, sur des milliers
  de scénarios (`-vault=malicious`).


## D25 — Politique réseau : « Wi-Fi seulement » veut dire « non facturé » (phase 5)

- Contexte : `SPEC.md` §10 prévoit `wifi-only` et `any` par dossier ; le cœur Go ne voit pas le
  réseau du téléphone.
- Choix : l'application signale le réseau par défaut au cœur (`POST /network`) : `unmetered`,
  `metered` ou `none`, d'après `NET_CAPABILITY_NOT_METERED`. Un Wi-Fi facturé (partage de
  connexion d'un autre téléphone) compte donc comme des données mobiles, ce que veut
  l'utilisateur. Un démon Linux ne signale rien : tous ses dossiers restent sur tout réseau.
- Un dossier interdit par le réseau est retenu dans le modèle, pas dans la configuration : il
  disparaît des `ClusterConfig` envoyées, ses pairs gardent ce qu'ils en savent et cessent de le
  compter comme source ou comme présent (pas de `stalled`). Au retour d'un réseau permis,
  l'échange reprend là où il s'était arrêté (`docs/PROTOCOL.md`). Aucun message nouveau.
- À chaque changement de réseau, les sessions sont fermées et tous les appareils rappelés : sur
  un téléphone, les connexions de l'ancien réseau sont mortes.
- L'application fournit aussi les adresses de l'appareil, que Go ne peut pas lister sur Android
  11 et plus (netlink refusé aux applications) ; ce sont elles qu'annoncent ses codes
  d'appairage.
- Reporté en phase 6 (`SPEC.md` §12) : la taille maximale par fichier en données mobiles et le
  plafond mensuel.

## D26 — « Sauvegardée sur N appareils » : même contenu, d'après les index reçus (phase 5)

- Un appareil compte pour une photo s'il en a annoncé une version égale ou plus récente, non
  supprimée, valide, de même type, et de même contenu (empreintes des blocs, ou cible d'un lien).
  Le contenu est exigé parce que deux versions concurrentes de même contenu sont fusionnées sans
  conflit (D8) : la version seule ne suffit pas.
- Le compte se fonde sur les index reçus : une copie annoncée par un appareil aujourd'hui
  déconnecté compte encore (il l'a, sauf perte de son côté) ; une copie en cours de transfert
  ne compte pas encore. Appareils de confiance et nœuds non fiables sont comptés à part, avec un
  résumé par dossier : sur au moins un appareil de confiance, sur des nœuds seulement, nulle
  part ailleurs.
- Écarté : demander aux pairs de confirmer à la volée (trafic, et rien pour les absents).

## D27 — Arrière-plan : WorkManager, déclencheur MediaStore (phase 5)

- Une tâche unique (« media ») attend un changement des images ou vidéos de MediaStore (délai de
  regroupement 5 s, au plus 60 s), avec la contrainte « réseau non facturé » si tous les dossiers
  qui envoient sont `wifi-only`, « connecté » sinon. Elle se réarme au début de chaque exécution,
  et l'application la réarme au lancement si sa contrainte ne correspond plus aux politiques.
- L'exécution démarre le cœur si le processus a été tué, rappelle tous les appareils, rescanne
  les dossiers, puis attend que tout ce qui peut s'échanger avec les appareils joints soit fait
  (`GET /exchanged`, deux fois de suite), en 9 minutes au plus (WorkManager en accorde 10).
- Service au premier plan (notification « Synchronisation en cours », type `dataSync`)
  seulement pour les exécutions déclenchées par une photo, le temps du transfert. Android le
  permet depuis l'arrière-plan à une application exemptée d'optimisation de batterie, ce que
  l'écran Réglages propose.
- Pas de réveil périodique en phase 5 : la réception est l'objet de la phase 6.

## D28 — Découverte locale du téléphone par `NsdManager` (phase 5)

- Le multicast de Go ne fonctionne pas dans une application Android (interfaces non listables,
  verrou multicast). L'application cherche `_hlekkr._tcp` avec `NsdManager` pendant qu'elle est
  visible et pendant une synchronisation en arrière-plan, et transmet au cœur chaque appareil
  connu trouvé (`POST /discovered`) ; le cœur vérifie que le nom d'instance commence par
  l'identifiant annoncé.
- Le téléphone ne s'annonce pas lui-même en phase 5 : c'est lui qui appelle ; les autres le
  joignent par les adresses de ses codes d'appairage quand il est sur leur réseau.

## D29 — Le dossier de l'appareil photo (phase 5)

- « Sauvegarder les photos » crée `DCIM/Camera` en envoi seul, partagé avec les appareils
  choisis, identifiant `photos-` suivi des 7 premiers caractères de l'identifiant du téléphone en
  minuscules (unique par téléphone, valide pour la configuration).
- « Wi-Fi seulement » est coché par défaut : sans taille maximale par fichier en données mobiles
  (phase 6), une vidéo pourrait épuiser un forfait. Un appui le décoche ; une photo prise en 4G
  part alors aussitôt. Remplacé en phase 6 par `any` avec 25 Mo par fichier (D32).
- Sur le pivot, le dossier proposé s'accepte comme les autres (`hlekkrctl folder add ID CHEMIN
  --type receiveonly`) : rien n'est accepté automatiquement.

## D30 — Sessions remplacées, rappel temporisé, réception relancée (phase 5)

Trois défauts trouvés sur l'émulateur en passant du Wi-Fi aux données mobiles :

- le pivot gardait la session dont la fermeture ne lui était jamais parvenue (partie par une
  interface disparue) et refusait chaque nouvelle connexion du téléphone, jusqu'à son délai
  d'inactivité (6 min 30) ; le départage par identifiant, prévu pour deux appels croisés
  simultanés, s'appliquait à tort. Désormais une nouvelle connexion remplace la session en place,
  sauf appel croisé à moins de 10 s d'écart ;
- le téléphone, refusé, rappelait aussitôt, des dizaines de fois par seconde. Une session de
  moins de 2 s retarde maintenant le rappel, avec un délai qui double. Un premier seuil de 10 s
  ralentissait la recette de la phase 4 (nœud redémarré plusieurs fois de suite : 53 s pour une
  étape qui en prend 5) ;
- une fois reconnecté, le téléphone ne renvoie pas ce que le pivot connaît déjà : une photo dont
  le transfert avait été interrompu attendait le prochain essai du pivot (jusqu'à 5 min). La
  connexion relance maintenant la réception de chaque dossier partagé.

Chacun a son test (`core/node/redial_test.go`), qui échoue sans la correction.

## D31 — Recette Android sur émulateur, suite de D5 (phase 5)

- Toujours aucun téléphone branché : la recette de la phase 5 tourne sur l'émulateur (Android 16,
  image 36.1), le pivot étant un démon de la machine hôte.
- L'image 36.1 est plus récente que l'émulateur installé (36.2.11, qui le signale) : la relecture
  d'une image de l'écran déclenche une assertion du pilote graphique invité, qui fait tomber
  `surfaceflinger` (échantillonnage de la barre de navigation) ou `system_server` (instantané
  d'une tâche quittée, par exemple au bouton Accueil). Contournements : GPU de l'hôte
  (`-gpu host`), navigation à trois boutons, captures par la console de l'émulateur, application
  arrêtée par `run-as … kill` plutôt que quittée. Mettre à jour l'émulateur ou installer une autre
  image est laissé à l'utilisateur.
- Le Wi-Fi simulé se coupe de lui-même de temps en temps, et parfois ne revient qu'au
  redémarrage de l'émulateur.
- Non vérifiable ici : une vraie 4G (le réseau « mobile » de l'émulateur passe par la machine
  hôte, et le pivot est joint à son adresse locale, pas à son adresse publique), le comportement
  d'un téléphone réel en veille profonde, la batterie (`SPEC.md` §13).

## D32 — Taille maximale par fichier en données mobiles, annoncée aux pairs (phase 6)

- Contexte : `SPEC.md` §10 prévoit « `any` avec taille maximale par fichier en données mobiles ».
  Le téléphone peut retenir ce qu'il reçoit, mais ce qu'il envoie, ce sont les autres qui le lui
  demandent.
- Choix : sur un réseau facturé, un dossier `any` avec `mobile_max_file_size` n'échange que les
  fichiers jusqu'à cette taille, dans les deux sens. La limite en vigueur part dans chaque
  `ClusterConfig` (`max_file_size`, nouveau champ, ignoré par une version antérieure) : les pairs
  ne demandent pas au téléphone les fichiers plus gros et le comptent comme absent pour eux. Le
  téléphone ne les tire pas, et refuse (`BLOCK_BUSY`) une demande de bloc en clair arrivée pendant
  un changement de limite.
- Un fichier retenu n'est ni une erreur ni une absence de progrès : il ne déclenche pas
  `stalled`, et s'affiche (« N fichiers de plus de 25 Mo attendent le Wi-Fi »). Un dossier où il
  ne reste que des fichiers retenus est « à jour », pas « en synchronisation », des deux côtés :
  rien n'y bouge (défaut vu sur l'émulateur, où l'état restait en synchronisation sur données
  mobiles). Le pair qui attend ces fichiers garde le téléphone dans sa liste « en attente de ». Il part au retour d'un réseau non facturé ou dès que la limite est
  relevée.
- Un bloc déjà présent localement (même contenu ailleurs dans le dossier) est copié sans rien
  demander : le fichier passe alors, sans données mobiles.
- Un nœud non fiable applique la limite à la taille chiffrée de l'entrée, un peu supérieure : un
  fichier juste sous la limite peut attendre le Wi-Fi.
- Dossier de l'appareil photo, et tout nouveau dossier : `any` avec 25 Mo par défaut (D29 imposait
  le Wi-Fi faute de cette limite). Une photo part en 4G, une vidéo attend le Wi-Fi.

## D33 — Plafond mensuel de données mobiles (phase 6)

- Le téléphone compte les octets de ses connexions (TLS compris, dans les deux sens) tant que le
  réseau est facturé, par mois civil à l'heure locale ; le compte est gardé dans `state.json`
  (toutes les 30 s s'il a changé, et à chaque changement de réseau : le processus peut être tué
  à tout moment).
- Plafond atteint : tous les dossiers sont retenus comme s'ils étaient `wifi-only`, et le
  problème `mobile-data-cap` s'affiche tant que le réseau est facturé. Le mois suivant ou un
  réseau non facturé lèvent la retenue.
- Le plafond est dépassé de ce qui était en cours de transfert à ce moment (quelques blocs de
  1 Mio au plus) : il protège d'un forfait épuisé, pas à l'octet près. Il ne compte que ce que
  fait l'application, pas ce que mesure l'opérateur (en-têtes IP, retransmissions).

## D34 — Réception sur le téléphone : réveil périodique (phase 6)

- Deux déclencheurs, toutes les 15 minutes, contrainte « réseau non facturé » si tous les
  dossiers actifs sont `wifi-only`, « connecté » sinon :
  - une **alarme** autorisée en veille (`setExactAndAllowWhileIdle`), réarmée à chaque
    déclenchement et au début de chaque synchronisation, qui met en file une synchronisation
    immédiate ;
  - la tâche périodique de WorkManager (15 min, le minimum), qui survit au redémarrage, où les
    alarmes sont perdues : sa première exécution réarme l'alarme.
  Une synchronisation périodique moins de 5 minutes après une autre est sautée.
- Pourquoi l'alarme : la recette sur émulateur, en veille profonde forcée, n'a rien reçu en 25
  minutes avec la seule tâche périodique. WorkManager attend la fin de son délai par une alarme
  qui n'est pas autorisée en veille : Android la reporte à la fenêtre de maintenance suivante (1 h
  après l'entrée en veille profonde, puis jusqu'à 6 h), **même pour une application exemptée de
  l'optimisation de batterie**. Un téléphone posé la nuit aurait reçu au mieux une fois par heure.
- L'exemption d'optimisation de batterie reste nécessaire : elle donne le réseau à l'application
  pendant la veille, et le droit aux alarmes exactes sans autre permission (Android l'indique par
  `exactAllowReason=allow-listed`). Sans elle, l'alarme est inexacte (10 minutes, jusqu'à 3/4 de
  retard) et Android peut couper le réseau : le délai de réception n'est plus garanti. L'écran
  Réglages la propose.
- La notification de transfert (service au premier plan) ne s'affiche que si des fichiers
  circulent : le cœur l'indique (`Transferring`) dès qu'il y a quelque chose à recevoir d'un
  appareil joint ou à lui faire parvenir. Un réveil qui ne trouve rien à faire reste invisible.
- Une synchronisation en arrière-plan s'arrête si rien n'a bougé depuis 60 s (aucun message
  d'index ni bloc échangé) : un appareil qui ne prend jamais un fichier (dossier suspendu, fichier
  en erreur chez lui) ne la fait plus durer neuf minutes tous les quarts d'heure. Elle ignore
  aussi ce que personne ne prendra : fichiers retenus par une limite, pairs en envoi seul,
  changements locaux d'un dossier en réception seule.

## D35 — Écrans de conflits et d'erreurs (phase 6)

- Un conflit se règle depuis le détail du dossier : le fichier et sa copie de conflit, avec
  taille, date et auteur, et trois choix (garder le fichier, garder la copie, garder les deux),
  ceux de `POST /conflicts/resolve` ; ce qui est écarté va dans la corbeille.
- L'auteur de la copie est lu dans son nom, qui porte l'appareil de la version perdante : son
  entrée d'index est celle de l'appareil qui a indexé la copie le premier, pas forcément l'auteur
  (défaut trouvé par un test instable).
- Les fichiers en erreur, les suppressions massives à confirmer et les changements locaux d'un
  dossier en réception seule s'affichent dans le même écran ; un problème de l'écran d'état qui a
  une action sur un dossier y mène.
- Un nom que le stockage partagé d'Android refuse (`" * : < > ? \ |`, permis sous Linux) est
  signalé en erreur dès la décision, avec ce motif, sans télécharger le fichier : sur
  l'émulateur, il était téléchargé en entier puis refusé au renommage (« operation not
  permitted »), en données mobiles le cas échéant.
- Accepter un dossier proposé ouvre un formulaire : emplacement (racine du stockage partagé
  suivie du libellé, modifiable), sens (envoi et réception par défaut), politique réseau.

## D36 — Logo (2026-12-04)

- Deux maillons de chaîne enlacés (« hlekkr » : maillon, en vieux norrois), un par appareil :
  turquoise pour l'un, violet pour l'autre, chacun interrompu là où l'autre passe dessus.
  Ellipses plutôt que maillons à bords droits : deux maillons droits sur le même axe ont des
  bords confondus et ne se croisent pas proprement. Le logo ne contient pas le nom du projet.
- `docs/img/logo.svg` (fond transparent, README) et `docs/img/icone.svg` (tuile sombre). La
  tuile porte une trame de points : l'échange de clés post-quantique (ML-KEM) repose sur des
  réseaux euclidiens.
- Android : icône adaptative (`res/drawable/ic_launcher_*.xml`, avec une variante monochrome
  pour les icônes à thème d'Android 13 et plus) et icône de notification blanche au trait plus
  épais. Les tracés sont les mêmes que ceux des SVG, vérifiés dans le lanceur de l'émulateur.
- Le panneau Omarchy garde ses glyphes d'état : son icône dit l'état de la synchronisation,
  pas le produit, et le manifeste des plugins n'a pas de champ d'icône.

## D37 — Traversée des pare-feu locaux (2026-12-05)

- Constat : ufw est actif sur Omarchy et ignore les connexions entrantes ; deux portables ne se
  joignaient donc pas sans ouvrir le port 22100, appairage compris. Syncthing passe grâce à
  QUIC (UDP : deux appels croisés depuis le même port traversent les deux pare-feu) et à ses
  relais publics, auxquels il reste connecté en permanence.
- Choix : la même idée en TCP, l'ouverture simultanée (`docs/PROTOCOL.md`, traversée des
  pare-feu). Un appareil qui écoute sur toutes les interfaces appelle depuis son port
  d'écoute ; la découverte locale fait appeler les deux côtés au même moment. Le préambule
  (`docs/CRYPTO.md` §2) décide du client TLS, que TCP ne donne plus. L'appairage passe aussi :
  l'utilisateur de la charge utile s'annonce avec le `DeviceID` du créateur, qui le rappelle.
- Le préambule est lié au `DeviceID` appelé plutôt qu'à une chaîne fixe : avec une chaîne fixe,
  publiée avec le code, un balayage d'Internet reconnaîtrait chaque pivot. Ainsi un client qui
  ignore le `DeviceID` n'obtient rien du pivot, pas même la poignée de main TLS
  (`TestHubExposure` le vérifie désormais). Contrepartie : un appareil qui répond à une adresse
  périmée ferme sans répondre, et l'événement `unexpected-peer` ne se produit plus dans ce cas ;
  l'appel échoue comme vers une adresse injoignable.
- Profil ufw dans le paquet (`/etc/ufw/applications.d/hlekkr`) pour ce que l'ouverture
  simultanée ne couvre pas : un téléphone n'écoute pas et ne s'annonce pas, il ne joint un
  portable derrière un pare-feu que si son port est ouvert, ou par le pivot.
- `SO_REUSEPORT` laisserait un second démon du même utilisateur partager le port d'écoute (et
  avant cela, ses dossiers étaient déjà ouverts : le port occupé n'arrêtait le second démon
  qu'après). D'où un verrou (`flock`) sur le fichier `lock` du répertoire d'état, pris avant
  d'ouvrir quoi que ce soit : un second démon sur le même état s'arrête aussitôt.
- Pas de compatibilité avec les versions précédentes : un appareil sans préambule ne se connecte
  plus. Aucun n'était déployé ; la version des messages (`protocol.Version`) ne change pas, le
  préambule porte la sienne dans son libellé.
- Écartés : QUIC (absent de la bibliothèque standard ; `quic-go` et `x/net/quic` chiffrent les
  paquets avec leur propre code, contraire à la règle « cryptographie : bibliothèque standard
  uniquement ») ; relais publics (serveur tiers, que le pivot remplace) ; ouverture du pare-feu
  par le paquet lui-même (un paquet ne change pas le pare-feu sans qu'on le lui demande).
- Vérification : `TestFirewallTraversal` fait tourner deux nœuds dans un espace de noms réseau
  (`unshare -rn`) où nftables ignore toute nouvelle connexion entrante : appairage, puis
  synchronisation d'un fichier. Ignoré sans `unshare` ni `nft`.

## D38 — Problèmes partagés dans le groupe (2026-12-05)

- Demande : voir depuis un portable les erreurs des autres appareils, dont certains (pivot, nœud
  non fiable) n'ont pas d'écran et ne sont surveillés par personne.
- Chaque appareil envoie la liste de ses problèmes (`ProblemReport`, `docs/PROTOCOL.md`) à ses
  appareils de confiance connectés : à l'ouverture de session, puis quand elle change. Elle est
  recalculée après les événements, au plus toutes les 10 s, et chaque minute sans événement pour
  les états qui ne dépendent que du temps (appareil absent).
- Les appareils de confiance gardent la dernière liste de chaque appareil et la relaient : le
  portable voit les problèmes du téléphone par le pivot, sans jamais joindre le téléphone. Une
  liste n'est relayée que si elle est nouvelle, ce qui arrête la propagation (comme les
  déclarations). Seule l'horloge de l'appareil d'origine date sa liste : le décalage d'horloge
  entre appareils n'a pas d'effet ; une horloge qui recule ne bloque pas les listes suivantes
  (l'horodatage de la dernière est conservé dans `state.json`).
- Jamais vers un nœud non fiable : les problèmes nomment des fichiers. Un nœud non fiable envoie
  les siens (bloc abîmé sur son disque…) ; un appareil de confiance ne les accepte de lui que
  s'ils sont les siens, et les relaie.
- Pas de signature par l'appareil d'origine : la session qui apporte la liste l'authentifie, et
  seul un appareil de confiance peut relayer la liste d'un autre. Un appareil de confiance
  pourrait inventer les problèmes d'un autre ; il a déjà les fichiers et les clés.
- Affichage : les problèmes de l'appareil, puis ceux des autres, avec le nom de l'appareil qui
  les signale et l'heure de sa liste. Sont omis : un problème qui porte sur cet appareil-ci (le
  pivot le trouve absent, or il est là) ; un problème déjà affiché qui porte sur un autre
  appareil ou sur ce que tous les appareils d'un dossier partagent (conflit, fiche de secours).
  Les problèmes des autres comptent dans l'état global et produisent une notification de bureau.
- La liste d'un appareil absent reste affichée, datée : c'est son dernier état connu, et
  l'absence elle-même produit `stale-device`.
- Actions : celles qui agissent sur les fichiers ou les clés restent sur l'appareil concerné.
  Un avertissement à effacer peut l'être d'un autre appareil (`DismissProblems`, `hlekkrctl
  dismiss … --source APPAREIL`), directement ou par un appareil de confiance connecté aux deux :
  sinon un avertissement du pivot resterait affiché partout jusqu'à une connexion ssh.
- Bornes : 200 problèmes par liste, erreurs d'abord ; au-delà, le dernier
  (`problems-truncated`) donne le nombre omis. Message 1 Kio, nom de fichier 4 Kio ; un problème
  de forme invalide (type, appareil) est écarté.
- Version de protocole 2, pour les deux nouveaux messages. La version 1 n'est plus acceptée :
  elle ne passait déjà plus le préambule (D37).

## D39 — Refonte de l'interface Android (2026-12-05)

- Constat, au premier essai sur un vrai téléphone : « le scan pour ajouter un appareil ne semble
  pas fonctionner ». Le code était lu, puis plus rien ne se voyait : la caméra se fermait, la
  connexion durait jusqu'à 30 s sans indicateur, et l'échec (en anglais, technique) s'affichait
  en bas d'un écran qui mélangeait « rejoindre un groupe » et « ajouter un appareil ». En
  amont, l'analyse d'image en 640×480 par défaut lit mal un code d'appairage, dense (adresses
  et jeton), affiché sur un écran.
- Scanner : analyse en 1600×1200 au plus, décodage insistant, code clair sur fond sombre lu
  aussi (`hlekkrctl pair` dans un terminal clair) ; un code qui n'est pas de l'application est
  signalé et le scan continue. Un code lu se suffit à lui-même : la connexion démarre, avec sa
  progression, puis son résultat ; un lien ouvert d'ailleurs demande confirmation. Le scanner
  accepte aussi le code `join` d'un appareil sans écran, que le téléphone adopte.
- Les erreurs du cœur restent en anglais (journaux, CLI) ; l'application traduit celles sur
  lesquelles on peut agir (code refusé, appareil injoignable, chaîne invalide, droits) et montre
  le message d'origine en petit, pour un rapport de bogue.
- Structure : quatre onglets inchangés ; les écrans au-dessus (dossier, appairage, formulaires,
  fiche) forment une pile, avec barre de titre et flèche de retour, sans la barre d'onglets. Les
  erreurs d'une action passent par un message en bas de l'écran (snackbar), plus en bas de page.
- Écran État : une phrase et une couleur pour l'état, le dernier échange plutôt que « 0 appareil
  connecté » (un téléphone ne se connecte que pour échanger), puis ce qui attend la personne :
  autorisations manquantes, dossiers proposés, problèmes avec leur action. L'identifiant de
  l'appareil passe dans Appareils, la version dans Réglages.
- Une autorisation est demandée là où elle bloque (accès aux fichiers pour accepter un dossier,
  caméra pour scanner), pas seulement dans Réglages.
- Icônes dessinées dans l'application (`ui/Icons.kt`), sans bibliothèque d'icônes : pas de
  dépendance ni de licence de plus. Couleurs dynamiques d'Android ; à défaut, le turquoise du
  logo. Dates relatives formatées en français par l'application : celles d'Android suivent la
  langue du système, et donnaient « Vu Yesterday » sur un téléphone en anglais.
- Sécurité : captures d'écran bloquées pendant l'affichage de la fiche de secours ; lien
  d'appairage copié comme contenu sensible ; code annulé en quittant l'écran qui l'affiche.

## D40 — Le téléphone s'annonce, l'ordinateur derrière un pare-feu l'appelle (2026-12-05)

- Constat : un téléphone ne s'appairait pas avec un portable derrière ufw sans ouvrir le port
  du portable (« cannot reach … i/o timeout »), alors que deux portables passent depuis D37. Le
  téléphone écoutait déjà sur son port et appelait depuis lui ; il ne s'annonçait pas : le
  portable ne pouvait ni le rappeler pendant l'appairage, ni l'appeler ensuite.
- Choix : le cœur du téléphone envoie ses annonces mDNS lui-même (`discovery.Announcer`), sans
  chercher ni répondre : Android garde le port 5353 pour son service, et le cœur ne peut pas y
  lister les interfaces. Elles partent d'un port quelconque, depuis chaque adresse IPv4 que
  l'application donne au cœur. Rien ne change côté ordinateur : un démon 0.7.0 rappelle déjà
  qui annonce `pair=`, et appelle un appareil connu qui s'annonce.
- Vie privée : le téléphone ne s'annonce que pendant un appairage, ou sur un réseau où
  l'application a trouvé un appareil connu ; un changement de réseau efface ce constat (autre
  type de réseau, autres adresses IPv4 ou autre préfixe IPv6 ; une nouvelle adresse IPv6
  temporaire n'en est pas un). Il ne diffuse donc pas son `DeviceID`, fixe, sur chaque Wi-Fi
  public ; un balayage de ces réseaux ne trouve pas son port, et sans le `DeviceID` rien n'y
  répond (préambule, D37). Ce constat repose sur une annonce que rien n'authentifie : sur un
  réseau public, qui connaît le `DeviceID` d'un ordinateur du groupe peut l'annoncer et faire
  s'annoncer le téléphone. Or un ordinateur annonce le sien sur tout réseau où il passe.
- Écart à `SPEC.md` §9 (« les appareils mobiles n'écoutent jamais ») : le téléphone écoutait
  déjà pendant que l'application tourne ; il est maintenant aussi appelé, sur le réseau local.
  La spec est mise à jour.
- Écarté : l'annonce par `NsdManager`. Le service d'Android annonce tant que l'enregistrement
  existe, y compris quand l'application est figée en arrière-plan, et ne laisse pas répéter
  l'annonce d'appairage toutes les 3 s. Le cœur, lui, n'annonce que quand il tourne vraiment.
- Limites : IPv4 seulement ; un réseau qui ne relaie pas le multicast (Wi-Fi invité) demande
  encore le profil ufw ou le pivot ; un ordinateur peut appeler en vain, pendant 15 minutes au
  plus, un téléphone qu'Android a figé.
- Vérification : `TestFirewallPhone` (pare-feu sur le seul port de l'ordinateur, téléphone sans
  mDNS du cœur) : appairage, synchronisation, reconnexion après une coupure. Sans les annonces,
  le même test échoue comme sur le vrai téléphone. `TestAnnouncer` : rien hors appairage tant
  qu'aucun appareil connu n'est vu, une annonce par adresse IPv4.

## D41 — Une fenêtre de gestion dans le plugin Omarchy (2026-12-06)

- Constat : sur un ordinateur, partager un dossier avec un appareil, le lui retirer, arrêter
  un dossier ou retirer un appareil ne se faisait qu'avec `hlekkrctl`. Un téléphone a ainsi
  créé un second dossier « Hlekkr » au lieu de recevoir celui de l'ordinateur : rien n'indiquait
  qu'un dossier se partage depuis l'appareil qui l'a, ni comment.
- Choix : une fenêtre dans le plugin existant (type `panel` en plus de `bar-widget`,
  `shell/Manager.qml`), ouverte par le bouton « Gérer les dossiers et les appareils » du panneau
  (touche `m`) ou par `omarchy-shell shell summon fr.rvier.hlekkr '{"folder": "ID"}'`. À gauche
  les dossiers, les dossiers proposés et les appareils ; à droite la fiche de l'élément choisi
  avec ses actions. Même règle que le panneau : aucune logique métier en QML, tout passe par
  `hlekkrctl` (`Service.qml`), et les fonctions pures sont dans `Model.js`, testées par node.
- Écartés : une application Qt en C++ (une chaîne de compilation de plus pour la même chose) ;
  une interface web servie par le démon (hors périmètre, `SPEC.md` §2, et une surface d'attaque
  à protéger) ; une interface en terminal (dépendance ou code d'affichage en plus ; ajoutée
  ensuite, D42). La fenêtre ne sert que dans le shell Omarchy.
- Les actions difficiles à défaire demandent confirmation, « Annuler » présélectionné : arrêter
  un dossier (ses fichiers restent), retirer un appareil (révocation transmise au groupe).
  Partager et retirer un partage n'en demandent pas : l'un défait l'autre.
- Un dossier créé depuis le panneau ou la fenêtre a maintenant un identifiant à suffixe
  aléatoire (`musique-ab12c`), comme sur Android : deux appareils qui créent « Musique » ne
  doivent pas obtenir par hasard le même identifiant, donc le même dossier avec deux clés.
- L'adoption n'accepte qu'une chaîne `…://join?…` : un texte collé ne devient jamais une autre
  commande ni une option de `hlekkrctl`.
- Omarchy garde la liste des fichiers d'un plugin vue à son démarrage : après une mise à jour
  qui ajoute des fichiers au plugin, `omarchy restart shell`.

## D42 — Une interface plein écran dans le terminal : `hlekkrctl ui` (2026-12-06)

- Constat : la fenêtre de gestion (D41) n'existe que dans le shell Omarchy. Sur le pivot, sur
  yacastvm ou sur un nœud sans écran, partager un dossier ou retirer un appareil restait une
  suite de commandes `hlekkrctl` avec des identifiants à recopier.
- Choix : une commande `hlekkrctl ui`, mêmes fonctions que la fenêtre : dossiers, dossiers
  proposés, appareils et problèmes à gauche, fiche de l'élément choisi à droite, actions au
  clavier, choix et saisies dans la colonne de droite. Elle lit l'API locale toutes les deux
  secondes, comme le panneau, et appelle l'API directement (`internal/tui`), sans passer par des
  sous-processus.
- Aucune dépendance de plus : le mode brut et la taille du terminal par `golang.org/x/sys/unix`,
  déjà là pour inotify ; l'affichage en séquences ANSI (écran alternatif, redessin complet de
  l'écran à chaque changement, mise à jour synchronisée pour éviter le scintillement). Les
  bibliothèques d'interface en terminal (bubbletea, tcell) apporteraient une dizaine de modules
  pour un écran à deux colonnes.
- L'état et l'affichage se testent sans terminal : une touche entre, un écran en texte sort, un
  faux démon enregistre les appels.
- Les mêmes confirmations que la fenêtre (arrêter un dossier, retirer un appareil, appliquer des
  suppressions), « non » par défaut : seule la touche `o` (ou `y`) confirme.
- Ce qui vient d'autres appareils (noms, libellés, messages de problème) passe au filtre avant
  d'atteindre le terminal : caractères de contrôle et marques de direction bidirectionnelles
  sont remplacés par « ? ». Sinon un nom d'appareil pourrait changer le titre de la fenêtre,
  déplacer le curseur ou maquiller l'affichage.
- Le chemin proposé pour un dossier offert est `~/` suivi de son libellé, sans séparateur ni point
  initial : un libellé « .. » ne mène plus hors du dossier personnel. Même correction dans le
  panneau (`Model.suggestedPath`).
- Hors Linux, la commande répond qu'elle n'existe que sous Linux, comme le démon.

## D43 — Partager, retirer un partage et retirer un appareil depuis le téléphone (2026-12-06)

- Constat : l'application montrait avec qui un dossier est partagé, sans pouvoir changer cette
  liste ni retirer un appareil du groupe ; il fallait un ordinateur. Arrêter un dossier existait,
  mais seulement dans le menu ⋮, où il se voit mal.
- Choix : mêmes actions que la fenêtre de gestion (D41) et `hlekkrctl ui` (D42). Sur la fiche
  d'un dossier, une croix par appareil sous « Partagé avec » et « Partager avec un appareil ».
  Une fiche d'appareil, ouverte depuis l'onglet Appareils : dossiers partagés avec lui (croix,
  « Partager un dossier »), identifiant entier à copier, adresses, « Retirer du groupe ».
  « Arrêter la synchronisation » est aussi en bas de la fiche du dossier.
- Différence avec l'ordinateur : retirer un partage demande confirmation sur le téléphone. Sur un
  écran tactile une croix se touche par mégarde, et l'appareil retiré ne reçoit plus rien jusqu'à
  ce qu'on le lui partage de nouveau. La confirmation rappelle que le retrait ne vaut que pour ce
  téléphone : un autre appareil qui partage le même dossier avec lui continue de le faire.
- Partager n'en demande pas : cela se défait par la croix.


## D44 — Lint Android sans erreur ; rien ne quitte le téléphone par les sauvegardes Android (2026-12-06)

- Constat : `lintDebug` relevait 6 erreurs et 68 avertissements. Lint ne fait pas partie de
  `make check` ; il se lance par `./gradlew lintDebug` dans `android/`.
- Sauvegardes et transfert d'appareil : depuis Android 12, `allowBackup="false"` n'empêche plus la
  copie vers un nouveau téléphone. Les secrets ne suivraient pas (Keystore, `noBackupFilesDir`),
  mais les index et la configuration si : le nouveau téléphone se serait fait une identité neuve
  à côté de l'historique de l'ancienne. Choix : tout exclure, sauvegarde en ligne comme transfert
  (`res/xml/data_extraction_rules.xml`, et `backup_rules.xml` pour Android 11). Un nouveau
  téléphone s'appaire comme un nouvel appareil, ce qui était déjà le cas après une désinstallation.
- Textes lus pendant la composition (`stringResource`, `LocalResources`) et non par le `Context`,
  qui ne suit pas un changement de configuration.
- Libellés des valeurs de l'API (états, problèmes, confiance…) : listés dans `ui/Labels.kt` au
  lieu d'être cherchés par leur nom (`getIdentifier`), invisible pour la compilation et pour lint,
  qui les croyait inutilisés. `mobile/strings_test.go` vérifie aussi cette liste. Les libellés
  `state_*`, réellement inutilisés (l'écran d'état a ses propres phrases), sont retirés.
- Pluriels là où un nombre de fichiers ou de jours pouvait valoir 1 (« 1 fichiers ») ;
  la légende de la sauvegarde nomme les fichiers (« 12 fichiers sur au moins un appareil de
  confiance »). `tools:locale="fr"` : le correcteur de lint lisait les textes en anglais.
- `core-ktx` déclaré : l'application appelait déjà `androidx.core`, apporté par les autres
  bibliothèques (`docs/DEPENDENCIES.md`).
- Gardés, avec leur raison sur place : l'alarme exacte sans `SCHEDULE_EXACT_ALARM` (elle vient de
  l'exemption de batterie, vérifiée par `canScheduleExactAlarms()`, ce que lint ne sait pas voir)
  et le long tracé des points de l'icône (dessiné une fois par le lanceur).
- Reste `OldTargetApi` : l'application cible Android 16 (API 36) et la plateforme 37 est
  installée. Le SDK 37 apporte la permission `ACCESS_LOCAL_NETWORK`, qui accompagne la protection
  du réseau local d'Android 17 ; viser Android 17 devrait la rendre obligatoire pour la
  découverte et les connexions locales, le cœur de l'application. Ce passage se fera à part,
  avec la demande d'autorisation et des essais sur le téléphone.

## D45. Une proposition de dossier disparaît avec son dossier ; on peut l'ignorer (2026-12-06)

- Constat : « Hlekkr », arrêté sur le téléphone, restait proposé sur le xps. Le démon n'effaçait
  jamais une proposition : seul un redémarrage la faisait disparaître. Et aucune interface ne
  permettait d'écarter un dossier proposé dont on ne veut pas sur cet appareil.
- Retrait : quand la `ClusterConfig` d'un pair ne liste plus un dossier, la proposition de ce
  pair disparaît ; un autre pair de confiance connecté qui le liste encore la reprend. De même
  pour un appareil retiré du groupe. Un dossier « Wi-Fi seulement » d'un téléphone passé en
  données mobiles disparaît donc des propositions et revient avec le Wi-Fi : c'est le moment où
  il pourrait se synchroniser, et aucune interface ne notifie une proposition.
- Ignorer : `POST /offered/{id}/ignore`, `hlekkrctl folder ignore ID`, `x` dans
  `hlekkrctl ui`, « Ne pas synchroniser ici » dans la fenêtre Omarchy, « Ne pas synchroniser sur
  ce téléphone » sur Android, après confirmation partout (seules la ligne de commande et
  l'application Android permettent d'y revenir). Le choix est gardé dans la configuration
  (`[[ignored_folders]]` : identifiant, nom et appareil qui le proposait) : il tient après un
  redémarrage, et une nouvelle proposition du même dossier ne produit pas d'événement.
- Revenir sur ce choix, c'est accepter le dossier : `POST /folders` (`hlekkrctl folder add ID
  CHEMIN`, section « Dossiers ignorés » sur Android) le retire de la liste. Même si l'appareil qui
  le propose est absent, le dossier est partagé avec lui et attend sa clé, d'après ce que la
  configuration a gardé, au lieu d'en créer une nouvelle.
- `GET /status` donne la liste `ignored`. Pas de « ne plus ignorer » séparé : on n'y revient que
  pour accepter.

## D46. Option « Rester connecté » sur Android (2026-12-06)

- Écart à `SPEC.md` §10 (« pas de connexion permanente »), demandé : entre deux réveils (D34), le
  téléphone est injoignable ; un changement fait ailleurs attend jusqu'à 15 minutes, et un
  ordinateur qui reçoit les photos n'avance qu'aux réveils (le 2026-12-06, le xps a signalé
  « synchronisation bloquée » sur la copie des photos du téléphone, 20 Gio restants, pendant que
  l'application n'était pas ouverte).
- Choix : une option, désactivée par défaut : **Non**, **En Wi-Fi**, **Toujours**. Elle lance un
  service au premier plan qui garde le processus, donc le cœur, en vie et non gelé. Le cœur garde
  ses sessions (ping toutes les 45 s) et reste joignable sur son port. Notification sur un canal
  d'importance minimale, imposée par Android pour un service au premier plan.
- Type `specialUse` et non `dataSync` : depuis Android 15, un service `dataSync` est limité à 6 h
  par 24 h pour une application qui vise l'API 35 ou plus. `specialUse` n'a pas de limite ; la
  justification (`PROPERTY_SPECIAL_USE_FGS_SUBTYPE`) ne compte que pour le Play Store.
- Le service ne transfère rien lui-même : quand un dossier passe en `syncing` (fichiers à
  recevoir), il lance la synchronisation habituelle, qui tient le téléphone éveillé (verrou de
  WorkManager) et montre sa notification de transfert jusqu'à la fin.
- En Wi-Fi : sur un réseau facturé, le service s'arrête et une tâche WorkManager à contrainte
  « réseau non facturé » le relance. Le réveil périodique et l'ouverture de l'application le
  relancent aussi s'il manque. Android refuse ce démarrage en arrière-plan sans l'exemption
  d'optimisation de batterie : il ne reste alors que les réveils, comme sans l'option.
- Pas de démarrage au boot : la tâche périodique de WorkManager survit au redémarrage et relance
  le service au premier réveil, dans les 15 minutes.
- À mesurer : la consommation sur 24 h, option active en Wi-Fi (`SPEC.md` phase 6).

## D47. Android : un seul écran d'accueil, au style du site de l'auteur (2026-12-06)

- Demandé : l'interface était jugée austère, et quatre onglets pour une application qu'on ouvre
  surtout pour vérifier que tout va bien, c'était trop. Remplace, dans D39, la structure à quatre
  onglets et les couleurs dynamiques d'Android.
- Un seul écran : l'état en une phrase, les problèmes à régler, les dossiers (proposés et ignorés
  compris), puis les trois premiers appareils, connectés d'abord, avec **Tout voir →**. Un menu
  **+** (ajouter un appareil, un dossier, la sauvegarde des photos) et une roue dentée vers les
  Réglages, qui reçoivent l'identifiant du téléphone. Tirer vers le bas synchronise : le bouton
  dédié disparaît.
- Style repris du site de l'auteur (thème Gruvbox « Runes ») : fond, cartes bordées à coins de
  12 dp, jaune pour ce qui agit, orange pour les runes, aqua pour ce qui est sauf, rouge pour
  les erreurs ; titres très gras, noms et dates en chasse fixe ; un titre de section précédé de
  sa première lettre en rune. Le thème clair reprend la variante claire de Gruvbox de l'auteur.
  Quelques teintes sont foncées (thème clair) ou éclaircies (rouge du thème sombre) pour garder
  un contraste de 4,5:1 sur le texte.
- L'état est au centre d'une « pierre » sombre dans les deux thèmes, comme l'accueil du site :
  deux cercles et, entre eux, le nom de l'application puis ceux des appareils du groupe en
  runes, qui tournent pendant un transfert, avec une lueur de la couleur de l'état. Les runes
  sont calculées depuis le texte (`runes()`), le nom de l'application venant de `core/brand` ;
  elles sont décoratives, cachées aux lecteurs d'écran.
- Pas de police embarquée : Inter et la police de runes du site sont des fichiers web, et
  seraient une dépendance de plus avec sa licence. Les polices du système (Roboto, chasse fixe,
  runes de Noto) suffisent.
