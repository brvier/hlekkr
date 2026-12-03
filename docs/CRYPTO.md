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
  l'appareil. Un client TLS quelconque qui propose le bon groupe obtient la clé publique Ed25519
  du serveur (ce qu'impose TLS 1.3), pas son `DeviceID` (qui dépend aussi de la clé ML-DSA), ni son
  nom, ni sa version : le nom n'est échangé qu'après la vérification d'identité (§3).
- Aucune ALPN ni extension propre au projet : un client TLS quelconque n'apprend rien au-delà de
  la poignée de main (`SPEC.md` phase 3).
- Avant toute poignée de main, chaque adresse source (adresse IPv4, préfixe /64 en IPv6) a un
  crédit de connexions (10, renouvelé d'une connexion toutes les 2 s) et au plus 4 poignées de
  main simultanées ; le serveur en mène au plus 128 à la fois. Au-delà, la connexion TCP est
  fermée sans un octet envoyé.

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

Tant qu'un jeton est valide, le créateur accepte en serveur un client authentifié (§3) mais
inconnu. Une telle session ne peut porter qu'un seul message, `PairRequest`, dans le délai de 20 s ;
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

Le niveau de confiance accordé au nouvel appareil est toujours fixé par le membre (à la création du
jeton en sens `pair`, à l'adoption en sens `join`), jamais par le nouvel appareil. Après
l'appairage, la connexion est fermée ; les sessions ordinaires (§3) prennent le relais.

## 6. Nœuds non fiables

### 6.1 Clés de dossier

- `K` : 32 octets aléatoires par dossier et par génération `g` (entier, 1 à la création).
- Sous-clés, avec `info = étiquette ‖ 0x00 ‖ id du dossier ‖ 0x00 ‖ g (32 bits gros-boutiste)` :

```
K_noms    = HKDF-SHA-256(K, sel = "hlekkr-folder-v1", info("names"))
K_meta    = HKDF-SHA-256(K, sel = "hlekkr-folder-v1", info("meta"))
K_donnees = HKDF-SHA-256(K, sel = "hlekkr-folder-v1", info("data"))
```

- `K` n'est transmise qu'aux appareils de confiance, dans `ClusterConfig`, sur une session
  authentifiée (§3). Elle n'est jamais transmise à un nœud non fiable ni relayée par lui.
- Création : à l'ajout d'un dossier qui n'est proposé par aucun pair. Un dossier accepté depuis une
  proposition attend la clé d'un pair de confiance.
- Réception : seulement d'un pair de confiance (sinon : ignorée, événement visible). Génération
  inconnue : conservée. Même génération, clé différente (deux appareils ont créé le même dossier
  avant d'échanger leurs clés) : chaque appareil garde la plus petite des deux (ordre des octets),
  ce qui fait converger le groupe, et un événement est produit. En phase 2 aucune donnée n'est
  scellée, ce choix est donc sans perte ; la phase 4 devra traiter le cas d'entrées déjà scellées
  avec la clé écartée avant d'activer le scellement.
- Stockage : secret `folder-keys` (§1 : fichier `0600` sous Linux, Keystore sous Android), toutes
  générations conservées.

### 6.2 Identifiant opaque de fichier

`id = HMAC-SHA-256(K_noms, chemin)` où `chemin` est le chemin relatif normalisé (NFC, `/`).
Déterministe : tous les appareils de confiance calculent le même identifiant pour un même fichier,
d'une version à l'autre. Il change à chaque génération de clé.

### 6.3 Blocs chiffrés

Pour un bloc en clair `P` (au plus 1 Mio) de haché `h = SHA-256(P)` :

```
k_b = HMAC-SHA-256(K_donnees, h)
C   = AES-256-GCM(clé = k_b, nonce = 0¹², clair = P, données associées = "hlekkr-block-v1")
id_bloc = SHA-256(C)
```

- Chiffrement convergent à clé secrète : un même bloc donne le même chiffré sur tous les appareils
  de confiance, ce qui permet la déduplication, l'envoi des seuls blocs modifiés et la reprise.
- Le nonce nul est sûr parce que chaque clé `k_b` ne chiffre qu'un seul clair (celui dont elle
  dérive) : deux chiffrements avec la même clé produisent le même chiffré. Une réutilisation avec
  deux clairs différents exigerait une collision de SHA-256.
- Fuite assumée : le nœud non fiable voit l'égalité de deux blocs et leur taille.
- Lecture : vérifier `SHA-256(C) = id_bloc` attendu, déchiffrer (étiquette GCM), puis vérifier
  `SHA-256(P) = h` attendu. Tout échec est une altération.

### 6.4 Entrées scellées

Le nœud non fiable stocke, par fichier, une **enveloppe** en clair et une **entrée scellée** :

```
Envelope { id_dossier, id_fichier (32 o), génération, vecteur de versions, supprimé,
           blocs chiffrés [ (id_bloc, taille) ] }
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

Descellement par un appareil de confiance, chaque point étant vérifié :

1. génération connue, clé disponible ;
2. déchiffrement GCM réussi avec l'enveloppe comme données associées ;
3. `id_dossier` de l'enveloppe = dossier attendu ;
4. `HMAC(K_noms, chemin du FileInfo)` = `id_fichier` de l'enveloppe ;
5. vecteur de versions, indicateur de suppression et liste des blocs identiques entre enveloppe et
   `FileInfo` ;
6. pas de régression : pour un même nœud et un même fichier, une version strictement antérieure à
   une version déjà présentée par ce nœud est une altération (le nœud ne remplace une entrée que
   par une version qui la domine).

Tout échec produit l'événement « altération détectée » et l'entrée est ignorée : aucune donnée
locale n'est modifiée.

### 6.5 Ce que le nœud non fiable peut et ne peut pas faire

Il ne peut ni lire, ni forger, ni modifier une entrée ou un bloc sans détection (§6.3, §6.4), ni
déplacer une entrée d'un fichier à un autre (l'identifiant est dans les données associées), ni
fabriquer une suppression (elle exige une entrée scellée), ni annoncer ou révoquer un appareil
(§4). Il peut retenir des données, en servir d'anciennes à un appareil qui ne connaît rien de plus
récent, ou tout effacer. Il voit : identifiants opaques, nombre de fichiers, tailles, égalité de
blocs, vecteurs de versions (donc quels appareils modifient et à quel rythme), horaires d'activité.

### 6.6 Renouvellement de clé

Après révocation d'un appareil de confiance : nouvelle génération `g+1` créée par un appareil de
confiance, distribuée aux appareils de confiance restants, ré-envoi de toutes les entrées et de
tous les blocs avec les nouvelles clés (nouveaux identifiants), puis demande au nœud non fiable
d'oublier les générations antérieures. Déclenchement manuel en version 1.

### 6.7 Fiche de secours

Texte `hlekkr-recovery-v1:` suivi du base32 d'un message protobuf, et le même contenu en QR code :

- pour chaque dossier confié à un nœud non fiable : identifiant, libellé, générations et clés ;
- pour chaque nœud non fiable : `DeviceID`, adresses connues ;
- un secret de restauration `R` de 32 octets.

Le nœud non fiable conserve seulement `SHA-256("hlekkr-recovery-v1" ‖ R)`. Un nouvel appareil qui
présente `R` est accepté par le nœud non fiable comme membre de confiance **pour ce seul nœud**
(qui n'a aucun pouvoir sur les autres appareils), puis restaure les dossiers à partir des entrées
scellées. La fiche donne accès à toutes les données : elle se conserve comme une clé de coffre.
