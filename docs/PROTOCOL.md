# Protocole

Référence du protocole entre appareils (`SPEC.md` §9). Le schéma complet est
`core/protocol/pb/hlekkr.proto` ; ce document décrit l'enchaînement et les règles que le schéma ne
dit pas. La cryptographie est décrite dans `docs/CRYPTO.md`.

## Couches

1. **TCP**, port 22100 par défaut. Un appareil qui écoute sur toutes les interfaces appelle
   depuis son port d'écoute (traversée des pare-feu, ci-dessous).
2. **Préambule** : 32 octets de chaque côté, qui disent qui sera le client TLS (`CRYPTO.md` §2).
   Celui qui accepte une connexion n'envoie le sien qu'après avoir vérifié celui de l'appelant.
3. **TLS 1.3**, échange de clés `X25519MLKEM768` uniquement, certificats Ed25519 auto-signés des
   deux côtés (`CRYPTO.md` §2). Aucune ALPN.
4. **Trames** : longueur sur 4 octets gros-boutiste, puis un message protobuf `Message`. Taille
   maximale 16 Mio (`protocol.MaxMessageSize`) ; la taille annoncée est vérifiée avant toute
   allocation. Pendant l'authentification la limite est de 16 Kio. Un `Message` sans corps connu est
   une erreur de protocole.
5. **Session** : authentification, puis échange des configurations et des index, puis requêtes de
   blocs à la demande.

## Traversée des pare-feu

Un pare-feu qui refuse les connexions entrantes (ufw sur Omarchy) laisse passer les réponses aux
connexions sortantes. Deux appareils qui s'appellent au même moment, chacun depuis son port
d'écoute vers le port d'écoute de l'autre, passent donc tous les deux : les demandes de connexion
(SYN) se croisent, chaque pare-feu prend celle de l'autre pour la réponse à la sienne, et TCP
établit une seule connexion, ouverte des deux côtés à la fois (ouverture simultanée, RFC 9293
§3.5). Aucune règle de pare-feu n'est alors nécessaire.

- Un appareil qui écoute sur toutes les interfaces appelle depuis son port d'écoute
  (`SO_REUSEPORT`). Si ce couple d'adresses est encore occupé (connexion précédente en
  `TIME_WAIT`, une minute), l'appel part d'un port quelconque.
- Pour que les appels se croisent, chaque appareil appelle dès qu'il voit l'autre : une annonce
  mDNS d'un appareil connu et non connecté relance aussitôt l'appel. Un tour de découverte (une
  question et une annonce, au démarrage puis toutes les minutes) fait donc appeler les deux
  côtés à la fois. Un appel attend 10 s, pendant lesquelles TCP renvoie sa demande (après 1 s,
  3 s, 7 s) : l'autre a le temps d'appeler à son tour.
- TCP ne désigne plus de serveur quand les deux côtés ont appelé : le préambule le décide.
- Limites : chaque côté doit connaître l'adresse de l'autre, donc être sur le même réseau local
  (mDNS) ; un pare-feu qui refuse activement (RST, ICMP) au lieu d'ignorer fait échouer l'appel
  aussitôt. Un réseau qui ne relaie pas le multicast (Wi-Fi invité, isolation des clients)
  empêche aussi la découverte. Hors du réseau local, le pivot reste le point de rencontre.
- Pour ces cas, le paquet Arch installe un profil ufw : `sudo ufw allow hlekkr` ouvre le port.

Pendant un appairage, seul l'utilisateur de la charge utile connaît l'autre. Il s'annonce donc
sur le réseau local avec le `DeviceID` du créateur (enregistrement TXT `pair=`), et le créateur,
tant qu'un jeton est valide, le rappelle (`CRYPTO.md` §5). L'utilisateur de la charge utile
appelle toutes les adresses du créateur à la fois, renouvelle son annonce toutes les 3 s, et
accepte aussi une connexion entrante du créateur, pendant 30 s au plus.

### Téléphones

Un téléphone écoute sur son port pendant que l'application tourne (ouverte, ou pendant une
synchronisation en arrière-plan), mais ne cherche pas les autres appareils avec le mDNS du cœur :
Android garde le port 5353 pour son propre service, et le cœur ne peut pas y lister les
interfaces. L'application cherche avec `NsdManager` et transmet ce qu'elle trouve. Le cœur
envoie en revanche ses annonces lui-même (`discovery.Announcer`), au format ci-dessus, depuis un
port quelconque et depuis chaque adresse IPv4 que l'application lui donne (Linux envoie alors
le paquet par l'interface qui porte cette adresse) ; un appareil qui cherche les accepte comme
les autres. Il ne répond pas aux questions.

- Pendant un appairage, il s'annonce avec `pair=` comme ci-dessus : le créateur derrière un
  pare-feu le rappelle.
- Ensuite, il ne s'annonce que sur un réseau où il a trouvé un appareil connu : dès qu'il en
  trouve un, puis à chaque minute et à chaque synchronisation tant qu'il tourne. L'ordinateur
  l'appelle alors, et le téléphone, qui n'a pas de pare-feu, accepte. Un réseau nouveau (type ou
  adresses) efface ce constat. S'annoncer partout ferait connaître son `DeviceID`, qui ne change
  pas, à chaque réseau public où il passe.
- Limites : IPv4 seulement (une adresse IPv6 de lien demande l'interface, qu'Android ne donne
  pas au cœur) ; un téléphone figé par Android (application en arrière-plan) ne répond plus,
  et un ordinateur qui l'a vu l'appelle en vain pendant 15 minutes au plus.

## Version

Version courante : **2** (`protocol.Version`), seule acceptée (`protocol.MinVersion`). Chaque
`Auth` annonce un intervalle `[protocol_min, protocol_max]` ; la version retenue est le plus petit
des deux maximums. Intervalles disjoints : chaque côté ferme et produit l'événement
`protocol-incompatible`, visible dans l'état global (`CRYPTO.md` §3).

La version 2 ajoute les problèmes partagés (`ProblemReport`, `DismissProblems`). La version 1
n'est plus acceptée : elle ne passait déjà plus le préambule (`DECISIONS.md` D37, D38).

## Ouverture de session

```
client                                    serveur
  ── TLS 1.3 (X25519MLKEM768) ──────────────▶
  ── Auth (client) ─────────────────────────▶  vérifie l'identité, appareil connu ?
                                               sinon : fermeture, rien d'autre envoyé
  ◀──────────────────────────── Auth (serveur)
  vérifie : serveur = appareil appelé
  ── ClusterConfig ─────────────────────────▶
  ◀─────────────────────────── ClusterConfig
  ── IndexUpdate… ──────────────────────────▶
  ◀──────────────────────────── IndexUpdate…
  ◀──── BlockRequest / BlockResponse ──────▶   (dans les deux sens)
```

Délai total pour la poignée de main TLS et l'échange `Auth` : 20 s.

Si deux appareils s'appellent en même temps et obtiennent deux connexions (deux connexions de
sens opposés, c'est-à-dire de clients TLS différents, enregistrées à moins de 10 s d'écart),
chacun garde celle dont le client TLS a le `DeviceID` le plus petit (ordre des octets) et ferme
l'autre avec la raison `duplicate connection`. Les deux côtés appliquent la même règle sans se
concerter : ils s'accordent sur le client TLS de chaque connexion, même ouverte des deux côtés.

Dans tous les autres cas, une nouvelle connexion authentifiée remplace la session déjà ouverte
avec le même appareil (fermée avec la même raison) : s'il appelle, c'est qu'il ne l'a plus. C'est
le cas d'un téléphone qui change de réseau : sa fin de l'ancienne connexion a disparu avec
l'interface, et aucune fermeture n'a atteint l'autre côté, qui l'aurait gardée jusqu'à son délai
d'inactivité.

Une session qui se termine moins de 2 s après son ouverture (refusée par le pair juste après la
poignée de main) ne fait pas rappeler aussitôt : le rappel attend le délai de reconnexion, qui
double à chaque fois (jusqu'à `DialBackoffMax`, 1 min) et revient à 1 s après une session plus
longue. Le seuil est court pour qu'un pair qui redémarre quelques secondes après s'être connecté
soit rappelé sans attendre.

À l'ouverture d'une session, chaque dossier que le pair partage relance la réception : des
éléments déjà connus mais restés sans source (le pair était parti au milieu d'un transfert) sont
demandés aussitôt, sans attendre le prochain essai.

## Configuration de groupe : `ClusterConfig`

Envoyée à l'ouverture de session puis à chaque changement local (dossier ajouté, retiré, liste
d'appareils modifiée). Pour chaque dossier que l'émetteur partage avec le destinataire :

- `index_id` : identifiant aléatoire de l'index local de l'émetteur. Il change si l'index est
  recréé ; le destinataire oublie alors tout ce qu'il avait reçu de l'émetteur pour ce dossier.
- `peer_index_id`, `peer_max_sequence` : ce que l'émetteur a déjà reçu du destinataire (identifiant
  d'index et plus grand numéro de séquence). Le destinataire reprend l'envoi de son index à partir
  de là ; si `peer_index_id` ne correspond pas à son index, il renvoie tout.

Un dossier proposé par un pair mais absent localement produit l'événement `folder-offered`. Si le
dossier est ajouté plus tard pendant la même session, la dernière `ClusterConfig` du pair est
rejouée pour démarrer l'échange d'index. Une `ClusterConfig` qui ne liste plus un dossier retire
la proposition de ce pair (D45) : un autre pair de confiance connecté qui le liste encore la
reprend, sinon elle disparaît. Un appareil retiré du groupe retire de même ses propositions.

Un dossier que la politique réseau de l'émetteur interdit (dossier `wifi-only` d'un téléphone sur
données mobiles) est absent de ses `ClusterConfig` tant que dure ce réseau : le destinataire cesse
d'envoyer et de demander pour ce dossier, garde ce qu'il en a reçu, et ne compte plus l'émetteur
parmi les sources ni parmi les appareils présents (pas de problème `stalled`). Au retour d'un
réseau permis, l'émetteur envoie une nouvelle `ClusterConfig`, rejoue la dernière reçue et reprend
l'envoi de son index là où il s'était arrêté. Rien de cela n'est un nouveau message : un pair
d'une version antérieure y voit un dossier retiré puis remis.

`max_file_size` (non nul) : l'émetteur, un téléphone en données mobiles, n'échange pour l'instant
que les fichiers jusqu'à cette taille dans ce dossier (`docs/DECISIONS.md` D32). Le destinataire
ne lui demande pas les blocs des fichiers plus gros, le compte comme absent pour eux (ils
attendent sans être un blocage ni un problème `stalled`) et les demande dès qu'une `ClusterConfig`
relève ou retire la limite. Un bloc en clair d'un fichier plus gros, demandé quand même, reçoit
`BLOCK_BUSY`. Un pair d'une version antérieure ignore le champ : le téléphone refuse alors ces
blocs et le fichier reste en attente chez ce pair.

Chaque dossier porte `keys` et `key_generation` : toutes les générations de sa clé, envoyées
seulement aux appareils de confiance et acceptées seulement d'eux (`docs/CRYPTO.md` §6.1). La
`ClusterConfig` porte aussi `statements` : les annonces et révocations connues, au plus 1 000
(`docs/CRYPTO.md` §4).

`addresses` et `hub` : ce que l'émetteur dit de lui-même, c'est-à-dire son adresse publique
(`public_address`, vide sinon) et s'il est un pivot. Le destinataire garde au plus 8 adresses
valides et non locales par appareil, dans son état (pas dans sa configuration), et les essaie en
dernier (`SPEC.md` §6) ; il reporte `hub` dans sa configuration. Une session est authentifiée :
un appareil ne parle ainsi que pour lui-même. Les adresses locales ne sont pas annoncées ici :
la découverte locale les trouve.

## Appairage : `PairRequest`, `PairResponse`

Une session ouverte par un appareil inconnu n'est acceptée que pendant qu'un jeton d'appairage
est valide, et ne peut porter qu'une `PairRequest`, dans les 20 s. Sens `pair` : la requête porte
le jeton ; la réponse, la confiance accordée au nouvel appareil et les déclarations du groupe.
Sens `join` : le membre qui adopte envoie le jeton du nouvel appareil, la confiance qu'il lui
accorde et les déclarations du groupe ; la réponse confirme. Un jeton faux, expiré ou déjà
utilisé ferme la connexion sans réponse (événement `pairing-refused` chez le créateur du jeton).
Un appareil déjà connu qui envoie une `PairRequest` reçoit la `ClusterConfig` habituelle, qu'il
lit comme « déjà appairé ». Détails : `docs/CRYPTO.md` §5.

## Groupe : `DeviceAnnounce`, `DeviceRevoke`

Une déclaration acceptée (nouvelle) est relayée à tous les pairs connectés sauf celui qui l'a
envoyée. Une déclaration déjà connue n'est pas relayée, ce qui arrête la propagation.

## Index : `IndexUpdate`

Une entrée `FileInfo` par nom (chemin relatif NFC, séparateur `/`), avec son vecteur de versions,
son numéro de séquence local chez l'émetteur et la liste des empreintes SHA-256 de ses blocs de
1 Mio. Les entrées sont envoyées par ordre de séquence croissante, par lots d'au plus 1 000 entrées
et 4 Mio ; une entrée de fichier coûte environ 40 octets par Mio de données, ce qui borne un fichier
isolé à environ 400 Gio dans une trame de 16 Mio.

Une entrée reçue est vérifiée (`engine.ValidateRemote`) : nom valide et hors répertoire réservé,
taille cohérente avec les blocs, empreintes de 32 octets. Une entrée invalide est rejetée avec
l'événement `remote-entry-rejected` ; elle n'interrompt pas la session. `invalid = true` marque une
modification locale d'un dossier en réception seule : elle n'est jamais appliquée par les autres.

Règles de décision et de conflit : `SPEC.md` §8 et `docs/DECISIONS.md` D8 (versions égales,
contenus différents).

## Blocs : `BlockRequest`, `BlockResponse`

Une requête désigne un bloc par dossier, nom, position, taille et empreinte attendue. La réponse
porte le même `id` (corrélation choisie par le demandeur, unique dans la session) et soit les
données, soit un code :

| Code | Sens |
|---|---|
| `BLOCK_NOT_FOUND` | le fichier a changé ou le bloc ne correspond plus à l'empreinte |
| `BLOCK_NOT_SHARED` | dossier inconnu ou non partagé avec le demandeur |
| `BLOCK_INTERNAL` | erreur locale |
| `BLOCK_BUSY` | plus de 64 requêtes en cours pour ce pair, ou fichier au-delà de la limite de taille de l'émetteur (`max_file_size`) : réessayer plus tard ou ailleurs |

Le serveur relit le bloc sur disque et vérifie son empreinte avant de l'envoyer ; le demandeur la
vérifie à nouveau à la réception. Un bloc faux reçu d'un pair est une erreur visible, jamais écrit.

Le lecteur d'une session ne bloque jamais : les requêtes sont servies dans des fils séparés, et la
réponse « occupé » est immédiate. Les messages ordonnés (`ClusterConfig`, `IndexUpdate`) sont
traités dans l'ordre de réception.

## Problèmes : `ProblemReport`, `DismissProblems`

Version 2. Chaque appareil fait connaître la liste de ses problèmes, pour qu'un appareil sans
écran soit surveillé depuis les autres (`DECISIONS.md` D38).

- `ProblemReport{device, generated, problems}` : la liste des problèmes de `device`, datée par
  son horloge (nanosecondes Unix). Envoyée aux seuls appareils de confiance connectés : à
  l'ouverture de session (sa propre liste, puis celles qu'il garde des autres, sauf celle du
  destinataire), puis à chaque changement.
- Réception : ignorée si `device` est le destinataire ou un appareil inconnu de lui, si
  l'expéditeur est non fiable et `device` n'est pas lui, ou si elle n'est pas plus récente que
  la dernière gardée pour `device`. Sinon elle remplace la précédente et elle est relayée aux
  appareils de confiance connectés, sauf l'expéditeur et `device`.
- `Problem{level, kind, folder, device, name, message, since, dismissable}` : `level` vaut
  `warning` ou `error` (autre valeur : `warning`) ; `kind` suit `[a-z][a-z0-9-]{0,63}` et
  `device` est vide ou un `DeviceID`, sinon le problème est écarté. Au plus 200 problèmes par
  liste ; `message` est coupé à 1 Kio, `name` à 4 Kio, `folder` limité à 256 octets.
- `DismissProblems{kind, folder, device, target}` : demande à `target` d'effacer ses
  avertissements de ce type (et de ce dossier, de cet appareil quand ils ne sont pas vides).
  Acceptée d'un appareil de confiance seulement. Un appareil qui n'est pas `target` la transmet à
  `target` s'il y est connecté, sans aller plus loin.

## Maintien et fermeture

- `Ping` quand rien n'a été envoyé depuis 45 s ; la session est fermée si rien n'est reçu pendant
  6 min 30 s (quatre pings manqués).
- `Close{reason}` précède une fermeture volontaire ; la raison est journalisée et publiée dans
  l'événement `device-disconnected`.
- Reconnexion par l'appelant avec attente exponentielle de 1 s à 1 min, à ±20 % près.

## Nœud non fiable : `SealedIndexUpdate`, `VaultPurge`, blocs chiffrés

Un dossier partagé entre un appareil de confiance et un nœud non fiable passe par un lien
**scellé** (`docs/CRYPTO.md` §6) ; entre deux nœuds non fiables, rien ne passe.

- `ClusterConfig` vers un nœud : ni libellé, ni liste d'appareils, ni clés ; `index_id` dérive de
  l'index de l'émetteur et de sa clé courante (`docs/DECISIONS.md` D22). Du nœud vers un appareil
  de confiance : `retired_keys`, les clés qu'il refuse depuis une purge. Dans les deux sens,
  `resend` demande au destinataire de renvoyer tout son index pour ce dossier.
- `recovery` : les enregistrements publics des fiches de secours (16 au plus), acceptés seulement
  d'un appareil de confiance.
- `SealedIndexUpdate { dossier, index_id, entrées }` remplace `IndexUpdate` : chaque entrée est
  une enveloppe en clair pour le nœud (identifiant de fichier, version, suppression, identifiants
  et tailles des blocs chiffrés, clé) et l'entrée complète scellée. Mêmes lots qu'`IndexUpdate`.
  Un appareil de confiance ouvre chaque entrée et l'écarte si un contrôle échoue (événement
  `vault-tampered`, avertissement de niveau erreur) ; une entrée scellée avec une clé qu'il n'a
  pas est comptée comme illisible, sans plus.
- `BlockRequest.encrypted = true` : le bloc est désigné par son identifiant chiffré (SHA-256 du
  bloc chiffré) et sa taille chiffrée. Un nœud le lit dans son magasin ; un appareil de confiance
  le chiffre à partir de sa copie en clair. Le demandeur vérifie l'identifiant, puis, s'il est de
  confiance, le déchiffrement et l'empreinte en clair.
- `VaultPurge { dossier, génération, id_clé }` : d'un appareil de confiance vers le nœud, quand
  les conditions de `docs/CRYPTO.md` §6.6 sont remplies.
- `Auth.recovery_proof` : preuve d'une fiche de secours, présentée par un appareil qui restaure
  (`docs/CRYPTO.md` §6.7). Un nœud qui garde un coffre l'examine pour un client inconnu ; elle est
  ignorée partout ailleurs.

Ces messages, reçus pour un dossier qui n'est pas partagé de cette façon avec l'émetteur, sont
ignorés. `PairRequest` hors d'une session d'appairage est ignorée.
