# Construction cryptographique

Ce document décrit **avant implémentation** chaque assemblage de primitives utilisé par Hlekkr
(`SPEC.md` §0.3). Toute modification du code cryptographique commence par une modification de ce
document. Projet non audité : ce document dit ce qui est construit, pas que c'est sûr.

Primitives, toutes issues de la bibliothèque standard Go (1.27) :

| Usage | Primitive | Paquet |
|---|---|---|
| Échange de clés | X25519MLKEM768 (hybride) | `crypto/tls` |
| Signature classique | Ed25519 | `crypto/ed25519` |
| Signature post-quantique | ML-DSA-65 (FIPS 204) | `crypto/mldsa` |
| Hachage | SHA-256 | `crypto/sha256` |
| MAC, PRF | HMAC-SHA-256 | `crypto/hmac` |
| Dérivation | HKDF-SHA-256 | `crypto/hkdf` |
| Chiffrement authentifié | AES-256-GCM | `crypto/aes`, `crypto/cipher` |
| Aléa | CSPRNG du système | `crypto/rand` |

Toutes les étiquettes ci-dessous sont des constantes de `core/brand` ou du paquet concerné ; elles
contiennent toutes le préfixe `hlekkr-` et un numéro de version.

## 1. Identité d'appareil

- Deux paires de clés générées au premier lancement : Ed25519 et ML-DSA-65. Seules les graines
  (32 octets chacune) sont stockées ; les clés sont recalculées au chargement.
- `DeviceID = SHA-256(pubEd25519 ‖ pubMLDSA65)` (32 + 1952 octets hachés).
- Affichage : base32 (RFC 4648, majuscules, sans bourrage) des 32 octets, soit 52 caractères, en
  13 groupes de 4 séparés par `-`. Forme courte (journaux, noms de conflits) : les 7 premiers
  caractères.
- Identifiant court pour les vecteurs de versions : les 8 premiers octets du `DeviceID` (entier
  non signé gros-boutiste). Collision tolérée au sens où elle ne casse que l'ordre des versions de
  deux appareils d'un même groupe, avec une probabilité négligeable (2⁻⁶⁴ par paire).
- Fichier de clés `identity.key` : en-tête `hlekkr-identity-v1\n`, puis les deux graines.
  Linux : droits `0600` dans `$XDG_STATE_HOME/hlekkr/`. Android : le cœur passe par une interface
  de stockage de secrets implémentée en Kotlin, qui chiffre le fichier en AES-256-GCM avec une clé
  non exportable du Keystore Android.
- Format Android (`KeystoreSecretStore`) : une clé AES-256 générée dans le Keystore
  (`AndroidKeyStore`, alias `secrets-v1`, usage chiffrement et déchiffrement, mode GCM sans
  bourrage, nonce imposé aléatoire par le Keystore). Un fichier par secret dans le répertoire privé
  exclu des sauvegardes (`noBackupFilesDir/secrets/<nom>`) : nonce de 12 octets, puis texte chiffré
  et étiquette de 16 octets ; données associées : le nom du secret (un fichier renommé ne se
  déchiffre pas). Écriture dans un fichier temporaire, `fsync`, puis renommage. Un secret vide
  supprime le fichier. Seul ce chiffrement au repos est fait en Kotlin, avec les primitives du
  système : toute la cryptographie du protocole reste dans le cœur Go.

### Double signature

Primitive unique utilisée partout où l'identité signe (§3, §4) : pour un contexte `ctx` (au plus
255 octets, limite de ML-DSA) et un message `m` :

```
DoubleSign(ctx, m) = ( Ed25519.Sign(clé, ctx ‖ 0x00 ‖ m),
                       ML-DSA-65.Sign(clé, m, contexte = ctx) )
```

La vérification exige les deux signatures. Le contexte sépare les usages pour les deux
algorithmes : Ed25519 n'a pas de paramètre de contexte, il est donc préfixé au message.
Implémentation : `identity.SignDual`, `identity.VerifyDual`.

## 2. Transport

- TLS 1.3 uniquement (`MinVersion = MaxVersion = TLS 1.3`), `CurvePreferences = [X25519MLKEM768]`.
  Un pair qui ne propose pas ce groupe échoue à la poignée de main ; il n'existe aucun repli.
  Vérifié par l'essai `poc/tlspq` (phase 0) et par les tests de `core/transport`.
- Chaque côté présente un certificat X.509 auto-signé portant sa clé d'identité Ed25519, régénéré à
  chaque démarrage. `ClientAuth = RequireAnyClientCert`. La chaîne n'est pas validée
  (`InsecureSkipVerify`) : seule compte la vérification d'identité ci-dessous, faite avant tout
  message applicatif. Le certificat doit porter une clé Ed25519, sinon la connexion est fermée.
- Le certificat a un sujet vide et un numéro de série aléatoire : il ne nomme ni le logiciel ni
  l'appareil. Un client qui passe le préambule (ci-dessous) et propose le bon groupe obtient la
  clé publique Ed25519 du serveur (ce qu'impose TLS 1.3), pas son `DeviceID` (qui dépend aussi de
  la clé ML-DSA), ni son nom, ni sa version : le nom n'est échangé qu'après la vérification
  d'identité (§3).
- Aucune ALPN ni extension propre au projet : un client TLS quelconque n'apprend rien, pas même
  la poignée de main, puisqu'il ne connaît pas le préambule (`SPEC.md` phase 3).
- Avant toute poignée de main, chaque adresse source (adresse IPv4, préfixe /64 en IPv6) a un
  crédit de connexions (10, renouvelé d'une connexion toutes les 2 s) et au plus 4 poignées de
  main simultanées ; le serveur en mène au plus 128 à la fois. Au-delà, la connexion TCP est
  fermée sans un octet envoyé.

### Préambule

Avant TLS, chaque côté d'une connexion TCP envoie 32 octets :

```
préambule(rôle, id) = nonce ‖ SHA-256("hlekkr-preamble-v1" ‖ 0x00 ‖ rôle ‖ 0x00 ‖ id ‖ nonce)[0:16]
nonce : 16 octets aléatoires        rôle ∈ {"dial", "accept"}
```

- Celui qui appelle l'appareil `B` envoie aussitôt `préambule("dial", DeviceID de B)`.
- Celui qui accepte une connexion lit d'abord 32 octets et vérifie l'étiquette avec son propre
  `DeviceID`. Si elle est fausse, il ferme sans avoir rien envoyé. Sinon il répond
  `préambule("accept", son propre DeviceID)` et sera le serveur TLS ; l'appelant, qui vérifie
  cette réponse avec le `DeviceID` qu'il a appelé, sera le client.
- Deux appareils qui s'appellent au même moment peuvent obtenir une seule connexion TCP, ouverte
  des deux côtés à la fois (`PROTOCOL.md`, traversée des pare-feu). Chacun reçoit alors un
  préambule `dial` portant son propre `DeviceID` ; le client TLS est celui dont le nonce est le
  plus grand (ordre des octets). Nonces égaux : fermeture.

Le préambule n'est pas authentifié et n'a pas à l'être : il ne choisit que les rôles TLS. Un
intermédiaire qui le modifie ne peut que faire échouer la connexion, ce qu'il peut déjà, ou
intervertir les rôles, que l'`Auth` signe ensuite avec le canal (§3). Il ne contient pas de
secret : le `DeviceID` n'en est pas un, et qui le connaît peut reconnaître une connexion vers cet
appareil. Il apporte trois choses :

1. les rôles TLS, que TCP ne donne plus quand les deux côtés ont appelé ;
2. un client qui ignore le `DeviceID` de l'appareil (un balayage d'Internet contre le pivot)
   n'obtient rien, pas même la poignée de main TLS ;
3. aucune chaîne constante sur le réseau : pour qui ignore le `DeviceID`, le préambule est
   aléatoire.

Un appareil qui répond à une adresse à la place de l'appareil appelé (adresse périmée) ferme sans
répondre : l'appel échoue comme vers une adresse injoignable.

## 3. Authentification de session

Après la poignée de main, valeur liée au canal :

```
ekm = ExportKeyingMaterial("EXPORTER-hlekkr-auth-v1", nil, 32)
msg(role) = "hlekkr-auth-v1" ‖ 0x00 ‖ role ‖ 0x00 ‖ ekm        role ∈ {"client", "server"}
```

Message `Auth` (premier message de chaque côté) :

- versions de protocole acceptées (minimum, maximum) ;
- clé publique ML-DSA-65 ;
- `DoubleSign("hlekkr-auth-v1-" ‖ role, msg(role))` (§1).

Le rôle, présent dans le message et dans le contexte, empêche de renvoyer à un pair sa propre
signature.

Ordre : le client envoie `Auth` le premier. Le serveur vérifie, puis répond par son propre
`Auth`. Un client inconnu (hors session d'appairage) est donc rejeté sans avoir appris la clé
ML-DSA du serveur.

Versions de protocole : les intervalles `[minimum, maximum]` des deux côtés doivent se
recouvrir ; la version utilisée est le plus petit des deux maximums. Le serveur répond par son
`Auth` même si les intervalles sont disjoints (le client est alors déjà authentifié), pour que
chaque côté puisse signaler « version de protocole incompatible » avec l'identité du pair, puis
ferme.

Vérification par le destinataire :

1. clé Ed25519 = clé du certificat TLS du pair ;
2. `SHA-256(clé Ed25519 ‖ clé ML-DSA reçue)` = `DeviceID` attendu (appareil connu, ou `DeviceID`
   du QR code pendant un appairage) ;
3. les deux signatures sont valides sur `msg(role du pair)` ;
4. l'appareil n'est pas révoqué.

Tout échec ferme la connexion sans message d'erreur détaillé.

Auto-test d'un pivot : un pivot se connecte à sa propre adresse publique et attend sa propre
identité (`DeviceID` attendu = le sien). Le serveur accepte un client authentifié avec sa propre
identité et ferme aussitôt, sans session. Seul le détenteur des clés de l'appareil peut passer
cette vérification : elle n'ouvre rien à un tiers.

## 4. Déclarations signées (annonce, révocation)

Une déclaration est un message protobuf sérialisé une fois (`body`), transporté avec ses
signatures, et jamais re-sérialisé avant vérification :

```
SignedStatement { body, sig_ed25519, sig_mldsa }
(sig_ed25519, sig_mldsa) = DoubleSign("hlekkr-statement-v1", body)       (§1)
```

`body` (`StatementBody`) contient : type (annonce, révocation), `DeviceID` de l'émetteur, appareil
visé (`DeviceID` et, pour une annonce, ses deux clés publiques complètes), nom, niveau de confiance,
option `hub`, adresses, date d'émission (secondes Unix, horloge de l'émetteur), aléa de 16 octets.
Taille maximale d'un `body` : 8 Kio.

### Registre des clés publiques

Chaque appareil conserve les clés publiques (Ed25519, ML-DSA-65) des appareils qu'il connaît. Une
clé n'entre dans le registre que par l'un de ces deux chemins :

- une session authentifiée (§3) : les clés ont été vérifiées contre le `DeviceID` du pair ;
- une annonce acceptée : `SHA-256(clé Ed25519 ‖ clé ML-DSA)` de l'annonce = `DeviceID` visé.

Le registre permet de vérifier une déclaration émise par un appareil jamais rencontré directement.

### Acceptation

Une déclaration reçue (directement, dans une `ClusterConfig` ou dans une réponse d'appairage) est
acceptée si et seulement si :

1. `body` se décode et ne dépasse pas la taille maximale ;
2. les clés de l'émetteur figurent dans le registre (l'émetteur peut être l'appareil local) ;
3. les deux signatures sont valides ;
4. l'émetteur est, pour le destinataire, un appareil de confiance non révoqué, ou le destinataire
   lui-même ;
5. pour une annonce : les clés de l'appareil visé redonnent son `DeviceID`, et l'appareil visé
   n'est pas le destinataire.

Un émetteur connu mais non fiable : la déclaration est ignorée et produit un événement et un état
`warning` visibles (`SPEC.md` §5). Un émetteur inconnu : la déclaration est ignorée sans bruit ;
elle sera reproposée par la prochaine `ClusterConfig`, une fois l'émetteur connu. Un lot de
déclarations est donc traité jusqu'à un point fixe, quel que soit son ordre.

Effets :

- **annonce** d'un appareil inconnu : il est ajouté avec le nom, le niveau de confiance, l'option
  `hub` et les adresses de l'annonce, et « introduit par » l'émetteur ; événement visible. Une
  annonce ne modifie jamais le niveau de confiance d'un appareil déjà connu : seul un appairage
  explicite sur l'appareil local le fixe (`SPEC.md` §14) ;
- **révocation** : l'appareil visé est retiré de la configuration et de tous les dossiers, et ses
  sessions sont fermées. Une révocation qui vise l'appareil local est conservée et signalée, sans
  autre effet local.

Une révocation est définitive contre toute annonce antérieure ou égale (date d'émission) du même
appareil : rejouer une ancienne annonce ne le réintroduit pas. Seule une annonce **postérieure** à
la révocation, donc issue d'un nouvel appairage explicite sur un appareil de confiance, le
réintroduit. Les dates viennent de l'horloge de l'émetteur : un décalage d'horloge entre deux
appareils de confiance peut faire ignorer une réintroduction légitime (il suffit alors de refaire
l'appairage).

Les déclarations acceptées sont conservées (pour chaque appareil visé : la dernière annonce et la
dernière révocation) et relayées par tous les nœuds, y compris non fiables : envoi immédiat aux
pairs connectés (`DeviceAnnounce`, `DeviceRevoke`) et liste complète dans chaque `ClusterConfig`
(au plus 1 000 déclarations).

## 5. Appairage

### Jetons et charges utiles

- Jeton : 32 octets aléatoires, usage unique, validité 5 minutes, encodé en base32 dans la charge
  utile. Le créateur du jeton conserve seulement `SHA-256(jeton)`, le niveau de confiance et les
  dossiers à partager, et compare en temps constant. Une tentative avec un jeton faux ne consomme
  pas le jeton (256 bits ne se devinent pas) mais produit un événement.
- Deux sens (`SPEC.md` §5) :
  - `hlekkr://pair?id=…&token=…&addr=…&hub=…` : créé par un membre A, utilisé par le nouvel
    appareil B ;
  - `hlekkr://join?id=…&token=…&addr=…` : créé par le nouvel appareil N, utilisé par un membre A
    (« adopter »).
- `id` est le `DeviceID` du créateur ; `addr` ses adresses ; `hub` des adresses publiques de pivots
  connus du créateur, essayées après `addr`.

### Fenêtre d'appairage

Tant qu'un jeton est valide, le créateur accepte un appareil authentifié (§3) mais inconnu : en
serveur quand celui-ci l'appelle, ou en client quand le créateur le rappelle (ci-dessous). Une
telle session ne peut porter qu'un seul message, `PairRequest`, dans le délai de 20 s ;
tout autre message ou tout échec ferme la connexion sans détail. Fuite assumée : pendant la
fenêtre, un client quelconque apprend la clé ML-DSA et le nom du créateur (son `Auth`). Hors
fenêtre, un client inconnu est rejeté avant que le serveur n'envoie quoi que ce soit (§3).

### Déroulement

Dans les deux sens, celui qui utilise la charge utile appelle le créateur avec `DeviceID` attendu =
`id` de la charge utile (§3, étapes 1 à 3), et **n'envoie le jeton qu'après** cette vérification.
Un intermédiaire réseau ne peut donc ni obtenir le jeton ni se faire passer pour le créateur.

Sens `pair` (A crée, B utilise) :

1. B → A : `PairRequest { jeton, nom, adresses, hub }`.
2. A vérifie le jeton, enregistre B avec le niveau de confiance du jeton, émet l'annonce signée de
   B (§4) et répond `PairResponse { accepté, confiance, déclarations, nom, adresses, hub }`. Les
   déclarations décrivent le groupe : pour chaque appareil connu de A, une annonce valide ; A en
   signe une pour chaque appareil dont il connaît les clés et qui n'en a pas encore.
3. B enregistre A comme appareil de confiance, puis traite les déclarations (§4).

Sens `join` (N crée, A utilise) :

1. A connaît les clés de N par la poignée de main ; il signe l'annonce de N avec le niveau de
   confiance choisi sur A.
2. A → N : `PairRequest { jeton, nom, adresses, hub, confiance accordée à N, déclarations }`.
3. N vérifie le jeton, enregistre A comme appareil de confiance, traite les déclarations (§4) et
   répond `PairResponse { accepté, nom, adresses, hub }`.
4. A enregistre N avec le niveau choisi et diffuse l'annonce.

Rappel par le créateur (traversée des pare-feu, `PROTOCOL.md`) : pendant qu'il utilise une
charge utile, l'appareil l'annonce sur le réseau local (mDNS, `pair=<DeviceID du créateur>`). Le
créateur, tant qu'un jeton est valide, appelle en retour l'appareil qui l'annonce, en attendant
le `DeviceID` annoncé. La connexion obtenue, quel que soit le rôle TLS de chacun, suit les règles
ci-dessus : l'utilisateur de la charge utile vérifie l'identité du créateur avant d'envoyer le
jeton, et le créateur n'accepte qu'une `PairRequest`. L'annonce ne donne qu'une adresse à
appeler : un appareil qui l'annonce faussement obtient au plus l'`Auth` du créateur (la fuite de
la fenêtre d'appairage, ci-dessus) et rien sans le jeton. Le créateur rappelle chaque appareil
au plus une fois toutes les 5 s, et quatre au plus à la fois.

Le niveau de confiance accordé au nouvel appareil est toujours fixé par le membre (à la création du
jeton en sens `pair`, à l'adoption en sens `join`), jamais par le nouvel appareil. Après
l'appairage, la connexion est fermée ; les sessions ordinaires (§3) prennent le relais.

## 6. Nœuds non fiables

Vocabulaire : le **nœud** est l'appareil non fiable, en mode `vault` ; un **appareil de
confiance** est tout autre membre du groupe. Implémentation : `core/vault`.

### 6.1 Clés de dossier

- `K` : 32 octets aléatoires. Une clé appartient à une génération `g` (entier, 1 à la création du
  dossier) et se désigne par son identifiant `id_clé` (16 octets, voir ci-dessous).
- Dérivations, avec `info(étiquette) = étiquette ‖ 0x00 ‖ id du dossier ‖ 0x00 ‖ g (32 bits
  gros-boutiste)` :

```
id_clé    = HKDF-SHA-256(K, sel = "hlekkr-folder-v1", info("id"), 16 octets)
K_noms    = HKDF-SHA-256(K, sel = "hlekkr-folder-v1", info("names"), 32 octets)
K_meta    = HKDF-SHA-256(K, sel = "hlekkr-folder-v1", info("meta"), 32 octets)
K_donnees = HKDF-SHA-256(K, sel = "hlekkr-folder-v1", info("data"), 32 octets)
```

- `id_clé` est public (il figure dans chaque enveloppe) : HKDF étant une fonction pseudo-aléatoire,
  il ne dit rien de `K`.
- `K` n'est transmise qu'aux appareils de confiance, dans `ClusterConfig`, sur une session
  authentifiée (§3), toutes clés connues du dossier comprises. Elle n'est jamais transmise à un
  nœud ni relayée par lui. Réception : seulement d'un appareil de confiance (sinon : ignorée,
  événement visible).
- Création : à l'ajout d'un dossier qui n'est proposé par aucun pair. Un dossier accepté depuis une
  proposition attend la clé d'un appareil de confiance.
- **Plusieurs clés par génération** (D11, révisé en phase 4). Deux appareils qui créent le même
  dossier avant d'échanger leurs clés, ou qui renouvellent la clé en même temps, produisent deux
  clés de même génération. Chaque appareil garde **toutes** les clés reçues : une entrée scellée
  avec l'une reste lisible. La **clé courante**, celle qui sert à sceller, est la clé de plus haute
  génération, puis la plus petite (ordre des octets) : dès qu'ils connaissent les mêmes clés, tous
  les appareils choisissent la même. Un événement signale deux clés de même génération.
- Stockage : secret `folder-keys` (§1 : fichier `0600` sous Linux, Keystore sous Android).

### 6.2 Identifiant opaque de fichier

`id = HMAC-SHA-256(K_noms, chemin)` où `chemin` est le chemin relatif normalisé (NFC, `/`).
Déterministe : tous les appareils de confiance calculent le même identifiant pour un même fichier
et une même clé, d'une version à l'autre. Il change avec la clé.

### 6.3 Blocs chiffrés

Pour un bloc en clair `P` (au plus 1 Mio) de haché `h = SHA-256(P)` :

```
k_b     = HMAC-SHA-256(K_donnees, h)
C       = AES-256-GCM(clé = k_b, nonce = 0¹², clair = P, données associées = "hlekkr-block-v1")
id_bloc = SHA-256(C)
```

- Chiffrement convergent à clé secrète : un même bloc donne le même chiffré sur tous les appareils
  de confiance, ce qui permet la déduplication, l'envoi des seuls blocs modifiés et la reprise.
- Le nonce nul est sûr parce que chaque clé `k_b` ne chiffre qu'un seul clair (celui dont elle
  dérive) : deux chiffrements avec la même clé produisent le même chiffré. Une réutilisation avec
  deux clairs différents exigerait une collision de SHA-256.
- Fuite assumée : le nœud voit l'égalité de deux blocs et leur taille (taille du clair + 16).
- Lecture : vérifier `SHA-256(C) = id_bloc` attendu, déchiffrer (étiquette GCM), puis vérifier
  `SHA-256(P) = h` attendu. Tout échec est une altération.
- Un appareil de confiance garde, par dossier, la correspondance `(id_clé, h) → id_bloc` des blocs
  qu'il a chiffrés. Quand le nœud lui demande `id_bloc`, il retrouve `h`, relit le bloc dans un
  fichier local (haché vérifié), le chiffre et vérifie que le résultat a bien pour haché
  `id_bloc` avant de l'envoyer.

### 6.4 Entrées scellées

Le nœud stocke, par fichier, une **enveloppe** en clair et une **entrée scellée** :

```
Envelope { id_dossier, id_fichier (32 o), génération, id_clé (16 o), vecteur de versions,
           supprimé, blocs chiffrés [ (id_bloc, taille) ] }
sealed  = AES-256-GCM(K_meta, nonce aléatoire de 12 octets,
                      clair = FileInfo complet, données associées = octets de l'enveloppe)
```

- L'enveloppe est sérialisée une seule fois par l'appareil qui scelle ; ses octets sont stockés et
  retransmis tels quels, et servent de données associées. Le nœud peut la lire (il en a besoin
  pour comparer les versions et savoir quels blocs conserver) mais pas la modifier.
- `FileInfo` en clair contient : chemin, type, taille, date de modification, droits, supprimé,
  vecteur de versions, appareil auteur de la version, cible de lien symbolique, liste des blocs
  `(h, taille, id_bloc)`.
- Nonce aléatoire (`cipher.NewGCMWithRandomNonce`) : la borne de 2³² chiffrements par clé est
  très au-delà d'un usage personnel ; la clé change à chaque génération.
- Les entrées marquées invalides (modification locale d'un dossier en réception seule) ne sont pas
  scellées : elles ne sont envoyées à personne.

Descellement par un appareil de confiance, chaque point étant vérifié :

1. clé `(génération, id_clé)` connue ; sinon l'entrée est **illisible** (clé pas encore reçue),
   comptée et signalée, mais ce n'est pas une altération ;
2. déchiffrement GCM réussi avec l'enveloppe comme données associées ;
3. `id_dossier` de l'enveloppe = dossier attendu ;
4. `HMAC(K_noms, chemin du FileInfo)` = `id_fichier` de l'enveloppe ;
5. vecteur de versions, indicateur de suppression et liste des blocs (`id_bloc` et taille du
   chiffré = taille du clair + 16) identiques entre enveloppe et `FileInfo` ;
6. pas de régression : l'appareil de confiance garde, pour chaque nœud et chaque chemin, l'entrée
   retenue et la clé qui l'a scellée. Même clé (donc même `id_fichier`) et version strictement
   antérieure : altération (le nœud ne remplace une entrée que par une version qui la domine).

Tout échec des points 2 à 6 produit l'événement et le problème « altération détectée » ; l'entrée
est ignorée et aucune donnée locale n'est modifiée.

Une entrée descellée est traitée comme une entrée d'index **du nœud** : le nœud est, pour la
décision (`SPEC.md` §8), un appareil distant comme un autre, garde-fous compris. Les champs propres
au scellement (`id_bloc`, clé) sont rangés à part et ne se retrouvent jamais dans une entrée locale
ni dans un index envoyé à un appareil de confiance. Deux entrées d'un même chemin scellées avec des
clés différentes (renouvellement en cours) : la plus récente est retenue ; à versions égales ou
concurrentes, celle de la clé courante.

### 6.5 Ce que fait le nœud

- Il garde, par `id_fichier`, une seule entrée : la dernière reçue dont la version **domine**
  strictement celle qu'il a. Il ne l'adopte qu'après avoir obtenu tous ses blocs chiffrés (haché
  vérifié), auprès de l'appareil qui l'a annoncée ou d'un autre appareil de confiance.
- Version concurrente : il garde celle qu'il a. L'auteur de l'autre version la lit sur le nœud,
  voit le conflit et le règle comme tout conflit (`SPEC.md` §8), ce qui produit une version qui
  domine les deux.
- Il ne scanne rien et ne décide rien d'autre. Il transmet ses entrées aux appareils de confiance
  qui partagent le dossier.
- Blocs que plus aucune entrée ne référence : conservés pendant la durée de rétention de la
  corbeille (`SPEC.md` §8), puis supprimés.
- Stockage : un index SQLite (enveloppes, entrées scellées, identifiants) et un magasin de blocs
  (un fichier par `id_bloc`), sans aucune arborescence en clair.

Il ne peut ni lire, ni forger, ni modifier une entrée ou un bloc sans détection (§6.3, §6.4), ni
déplacer une entrée d'un fichier à un autre (l'identifiant est dans les données associées), ni
fabriquer une suppression (elle exige une entrée scellée), ni annoncer ou révoquer un appareil
(§4), ni ajouter une clé de dossier ou de restauration (acceptées des seuls appareils de
confiance). Il peut retenir des données, en servir d'anciennes à un appareil qui ne connaît rien de
plus récent, ou tout effacer. Il voit : identifiants opaques, identifiants de clés, nombre de
fichiers, tailles, égalité de blocs, vecteurs de versions (donc quels appareils modifient et à quel
rythme), horaires d'activité, identifiants des dossiers et des appareils.

Il ne reçoit pas les listes de problèmes des appareils de confiance (`ProblemReport`,
`docs/PROTOCOL.md`), qui nomment des fichiers. Il envoie la sienne ; un appareil de confiance ne
l'accepte que si elle est la sienne, et refuse ses demandes d'effacement d'avertissements.

### 6.6 Changement de clé courante, renouvellement, purge

Quand la clé courante d'un appareil de confiance change (renouvellement fait sur place, clé d'une
génération plus récente reçue, ou plus petite clé de même génération reçue), il renvoie **toutes**
ses entrées, scellées avec la nouvelle clé, à chaque nœud qui partage le dossier. L'appareil retient,
par dossier et par nœud, la clé avec laquelle il a tout envoyé.

Purge : un appareil de confiance demande au nœud d'oublier les autres clés quand, pour ce dossier,

1. il n'a plus rien à recevoir ;
2. chacune de ses entrées locales est présente sur le nœud, scellée avec la clé courante `K` (de
   génération `g`), avec la même version ;
3. aucune entrée du nœud n'est restée illisible pendant la session.

Il envoie alors `VaultPurge { dossier, id_clé de K, g }`, une fois par clé. Le nœud supprime toute
entrée scellée avec une autre clé de génération inférieure ou égale à `g`, et aussitôt les blocs
qui ne sont plus référencés (ils restent lisibles avec l'ancienne clé). Il retient ces clés comme
**retirées** : toute entrée scellée avec une clé retirée, ou d'une génération inférieure à `g`, est
ensuite refusée. Il annonce les clés retirées dans sa `ClusterConfig` : un appareil de confiance
dont la clé courante est retirée affiche un avertissement (clé dépassée, à recevoir d'un appareil
de confiance en connexion directe).

Les entrées supprimées par une purge appartiennent à des appareils dont la clé courante n'est pas
`K` ; quand ils l'adoptent, ils renvoient tout. Leurs données ne sont donc jamais perdues : elles
restent chez eux, et reviennent sur le nœud dès qu'ils ont la clé courante.

Renouvellement après révocation d'un appareil de confiance (`SPEC.md` §14) : nouvelle génération
`g+1` créée par un appareil de confiance, distribuée aux appareils de confiance restants, puis le
mécanisme ci-dessus (renvoi complet, purge). Déclenchement manuel en version 1. Limite : une clé
ne circule qu'entre appareils de confiance en connexion directe ; un appareil qui ne joint ses
pairs que par le nœud ne reçoit pas la nouvelle clé (il le signale).

Après un changement de clé, un appareil de confiance redemande au nœud tout son index (`resend`
dans `ClusterConfig`) pour lire les entrées qui lui étaient illisibles.

### 6.7 Fiche de secours

Contenu, produit par un appareil de confiance :

- un secret de restauration `R`, 32 octets aléatoires, propre à chaque fiche ;
- pour chaque dossier confié à un nœud : identifiant, libellé, toutes ses clés (génération et
  `K`) ;
- pour chaque nœud : `DeviceID` et adresses connues ;
- la date de production.

Texte : `HLEKKR-RECOVERY-V1:` suivi du base32 (RFC 4648, majuscules, sans bourrage) du message
protobuf `RecoverySheet`, imprimé par groupes de six caractères ; le même texte en QR code quand il
y tient. À la lecture, la casse, les espaces, les retours à la ligne et tout texte qui précède le
préfixe sont ignorés : une fiche retapée, ou la sortie complète de la commande qui l'a imprimée, se
relit. La fiche donne accès à toutes les données : elle se conserve comme une clé de coffre.

Paire de clés de restauration, dérivée de `R` (même construction que l'identité, §1) :

```
graine_ed = HKDF-SHA-256(R, sel = "hlekkr-recovery-v1", info = "ed25519", 32 octets)
graine_ml = HKDF-SHA-256(R, sel = "hlekkr-recovery-v1", info = "mldsa65", 32 octets)
```

L'appareil qui produit la fiche n'en garde que l'**enregistrement** public
`RecoveryRecord { clé publique Ed25519, clé publique ML-DSA-65, date, [(dossier, id_clé)]
couverts }`. Les enregistrements circulent dans `ClusterConfig` vers tous les appareils, nœuds
compris, et ne sont acceptés que d'un appareil de confiance (seize au plus, les plus récents).

Restauration : le nouvel appareil se connecte au nœud avec, dans `Auth.recovery_proof`, le message
`RecoveryProof { clé publique Ed25519, DoubleSign("hlekkr-recovery-v1", "hlekkr-recovery-v1" ‖
0x00 ‖ ekm) }` (§1, §3). Le nœud, face à un client inconnu, cherche l'enregistrement de cette clé
publique et vérifie les deux signatures avec ses clés. La preuve est liée au canal (`ekm`) : elle
ne se rejoue pas. En cas de succès, le client est enregistré comme appareil de confiance pour ce
seul nœud (qui n'a aucun pouvoir sur les autres appareils ; il n'est annoncé à personne), et les
coffres des dossiers que l'enregistrement couvre lui sont partagés. Il lit alors les entrées
scellées avec les clés de la fiche et reconstitue les dossiers, chacun dans un répertoire vide.
Seul un nœud qui garde au moins un coffre examine une preuve ; un appareil de confiance n'en
accepte jamais.

Côté appareil qui restaure, le secret `R` reste dans le stockage des secrets tant qu'un nœud de la
fiche ne l'a pas accepté (avertissement « restauration en attente ») ; il est effacé dès que tous
l'ont accepté. La preuve n'est envoyée qu'aux nœuds listés sur la fiche.

Limite : un appareil neuf n'a rien vu avant la restauration ; il ne peut pas distinguer une
ancienne version valide, présentée par le nœud à la place de la dernière, de la dernière. Les
contrôles du §6.4 (régression) ne protègent que les appareils qui ont déjà vu une version plus
récente.

Ce que contient l'état d'un appareil, nœud compris : des clés publiques de restauration seulement.
Seule la fiche permet la restauration. Sans fiche et sans appareil de confiance survivant, les
données du nœud sont irrécupérables.

Problème « aucune fiche de secours » : un dossier partagé avec un nœud dont la clé courante
`(dossier, id_clé)` n'est couverte par aucun enregistrement connu. Après un renouvellement de clé,
la fiche est donc à refaire.
