# Protocole

Référence du protocole entre appareils (`SPEC.md` §9). Le schéma complet est
`core/protocol/pb/hlekkr.proto` ; ce document décrit l'enchaînement et les règles que le schéma ne
dit pas. La cryptographie est décrite dans `docs/CRYPTO.md`.

## Couches

1. **TCP**, port 22100 par défaut.
2. **TLS 1.3**, échange de clés `X25519MLKEM768` uniquement, certificats Ed25519 auto-signés des
   deux côtés (`CRYPTO.md` §2). Aucune ALPN.
3. **Trames** : longueur sur 4 octets gros-boutiste, puis un message protobuf `Message`. Taille
   maximale 16 Mio (`protocol.MaxMessageSize`) ; la taille annoncée est vérifiée avant toute
   allocation. Pendant l'authentification la limite est de 16 Kio. Un `Message` sans corps connu est
   une erreur de protocole.
4. **Session** : authentification, puis échange des configurations et des index, puis requêtes de
   blocs à la demande.

## Version

Version courante : **1** (`protocol.Version`). Chaque `Auth` annonce un intervalle
`[protocol_min, protocol_max]` ; la version retenue est le plus petit des deux maximums. Intervalles
disjoints : chaque côté ferme et produit l'événement `protocol-incompatible`, visible dans l'état
global (`CRYPTO.md` §3).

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

Si deux appareils s'appellent en même temps, chacun garde la connexion ouverte par l'appareil dont
le `DeviceID` est le plus petit (ordre des octets) et ferme l'autre avec la raison
`duplicate connection`. Les deux côtés appliquent la même règle sans se concerter.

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
rejouée pour démarrer l'échange d'index.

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
| `BLOCK_BUSY` | plus de 64 requêtes en cours pour ce pair : réessayer plus tard ou ailleurs |

Le serveur relit le bloc sur disque et vérifie son empreinte avant de l'envoyer ; le demandeur la
vérifie à nouveau à la réception. Un bloc faux reçu d'un pair est une erreur visible, jamais écrit.

Le lecteur d'une session ne bloque jamais : les requêtes sont servies dans des fils séparés, et la
réponse « occupé » est immédiate. Les messages ordonnés (`ClusterConfig`, `IndexUpdate`) sont
traités dans l'ordre de réception.

## Maintien et fermeture

- `Ping` quand rien n'a été envoyé depuis 45 s ; la session est fermée si rien n'est reçu pendant
  6 min 30 s (quatre pings manqués).
- `Close{reason}` précède une fermeture volontaire ; la raison est journalisée et publiée dans
  l'événement `device-disconnected`.
- Reconnexion par l'appelant avec attente exponentielle de 1 s à 1 min, à ±20 % près.

## Messages réservés

`SealedIndexUpdate`, `VaultPurge` et `BlockRequest.encrypted` (phase 4) existent dans le schéma
dès la version 1. Reçus hors de leur contexte, ils ferment la session. `PairRequest` hors d'une
session d'appairage est ignorée.
