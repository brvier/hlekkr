# API locale

Le démon expose une API HTTP/JSON sur un socket Unix, `$XDG_RUNTIME_DIR/hlekkr.sock`, avec les
droits `0600` : seul l'utilisateur qui lance le démon y a accès. Il n'y a pas d'authentification
en plus ; aucune API n'écoute sur le réseau.

`hlekkrctl` en est le client, et `hlekkrctl --json …` affiche les réponses telles quelles. Le
panneau Omarchy l'utilise de cette façon ; l'application Android appelle les mêmes routes par
`mobile.Call` sans passer par un socket.

```sh
curl --unix-socket "$XDG_RUNTIME_DIR/hlekkr.sock" http://x/status
```

En cas d'échec, la réponse a un code 4xx ou 5xx et le corps `{"error": "…"}` :

| Code | Cas |
|---|---|
| 400 | corps ou paramètre invalide, demande refusée (dossier partagé avec un appareil non fiable avant la phase 4, jeton d'appairage refusé par l'autre appareil, déjà configuré) |
| 404 | dossier, appareil ou fichier inconnu |
| 500 | erreur interne (écriture de la configuration, des clés) |

## État

| Route | Réponse |
|---|---|
| `GET /status` | état global : `state` (`ok`, `syncing`, `warning`, `error`), `deviceId`, `name`, `version`, nombre de dossiers et d'appareils, `problems`, `offered` (dossiers proposés par un pair et absents ici), `ignored` (dossiers proposés mis de côté : `id`, `label`, `device` ; D45), `listen`, `refusedConnections` (connexions fermées avant la poignée de main par la limite par adresse), `network` sur un téléphone (dernier réseau signalé : `unmetered`, `metered` ou `none`) avec `mobileData` (données mobiles du mois : `month`, `used` en octets, `cap`, `capReached`), et `hub` pour un pivot ou si `ddns_command` est configurée (voir ci-dessous) |
| `GET /folders` | liste des dossiers (voir ci-dessous) |
| `GET /folders/{id}` | un dossier |
| `GET /devices` | liste des appareils : `id`, `name`, `trust`, `hub`, `addresses`, `connected`, `address`, `lastSeen`, `problem`, `introducedBy` |
| `GET /events?since=N&follow=1` | événements, une ligne JSON par événement (`application/x-ndjson`) ; avec `follow`, la connexion reste ouverte et une ligne vide est envoyée toutes les 30 s |

`hub` : `hub`, `publicAddress`, `selfTest` et `selfTestOk` (dernier auto-test, dernier réussi),
`selfTestError`, `lastExternal` (dernière session ouverte par un appareil connu depuis une
adresse non locale), `ddns`, `ddnsOk`, `ddnsError` (`docs/PIVOT.md`).

Un dossier contient sa configuration (`id`, `label`, `path`, `type`, `devices`, `paused`,
`network` : `any` ou `wifi-only`, `mobileMaxFileSize` : taille maximale par fichier en données
mobiles, en octets, 0 pour aucune), son état (`state`, `localFiles`, `localBytes`, `needFiles`, `needBytes`, `needDeletions`,
`pendingDeletions`, `errors`, `conflicts`, `lastScan`, `lastSync`), `waiting` (éléments attendus
de chaque appareil absent, ou limité par la taille pour les fichiers trop gros), `waitingNetwork`
(le réseau actuel interdit ce dossier : il n'échange rien), `sizeLimit` (taille maximale en
vigueur ici, sur données mobiles), `heldFiles` (fichiers que la dernière réception a laissés pour
un autre réseau, à cause de cette limite ou de celle de l'appareil qui les a), `keyGeneration` (0 tant qu'aucune clé n'est connue) et les
informations de progression (`lastProgress`, `lastPull*`).

Nœud non fiable (`docs/CRYPTO.md` §6) :

- sur un appareil de confiance, `nodes` liste les nœuds non fiables qui gardent le dossier :
  `device`, `tampered` (altérations détectées), `lastTamper`, `lastTamperAt`, `unreadable`
  (entrées scellées avec une clé absente ici), `keyRetired` (le nœud refuse la clé courante) ;
- sur le nœud, un coffre a `type` `vault`, pour chemin son répertoire d'état, et `vault` :
  `entries` (suppressions comprises), `deleted`, `blocks`, `bytes`, `needed`, `neededBytes`.
  `localFiles` y compte les entrées qui ne sont pas des suppressions.

### Problèmes

Chaque problème a `level` (`warning` ou `error`), `kind`, `message`, et selon le cas `folder`,
`name`, `device`, `since` et `action` (la commande qui le résout).

Les problèmes de cet appareil viennent d'abord, puis ceux que les autres appareils ont signalés
(`DECISIONS.md` D38). Ces derniers ont en plus `source` (l'appareil qui a le problème),
`sourceName` et `reported` (l'heure de sa liste) ; ils comptent dans `state`. De leurs actions,
seule `dismiss` reste : elle passe par `POST /problems/dismiss` avec `source`. Un problème qui
porte sur cet appareil-ci n'est pas repris, ni un problème déjà présent qui porte sur un appareil
ou sur un conflit, une fiche de secours.

| `kind` | Signification | `action` |
|---|---|---|
| `root-missing` | la racine du dossier n'existe plus (disque non monté ?) ; rien n'est propagé | — (le dossier reprend seul) |
| `folder-error` | le dossier ne peut pas être ouvert | — |
| `mass-deletion` | suppressions en attente de confirmation (`SPEC.md` §8) | `confirm-deletions` |
| `file-error` | un fichier ne peut être ni lu ni écrit | — |
| `conflict` | copie de conflit présente | `resolve-conflict` |
| `waiting-peer` | des changements attendent un appareil absent depuis plus de `waiting_peer_hours` | — |
| `stale-device` | appareil non vu depuis plus de `stale_device_days` | — |
| `protocol-incompatible` | l'appareil parle une version de protocole incompatible | — |
| `stalled` | des éléments à recevoir d'un appareil connecté n'avancent plus depuis 10 min | — |
| `untrusted-statement` | une annonce ou une révocation signée par un appareil non fiable a été ignorée | `dismiss` |
| `key-rotation-needed` | un appareil de confiance qui connaissait la clé du dossier a été révoqué | `rotate-key` |
| `self-revoked` | un membre du groupe a révoqué cet appareil | `dismiss` |
| `hub-unreachable` | le pivot ne se trouve pas à son adresse publique (deux auto-tests ratés) et aucun appareil ne s'y est connecté depuis l'extérieur depuis une heure | — |
| `ddns-failed` | la commande de DNS dynamique a échoué deux fois de suite | — |
| `vault-tampered` | un nœud non fiable a présenté une entrée ou un bloc altéré, échangé, rejeté ou forgé ; rien n'a été appliqué (niveau `error`) | `dismiss` |
| `vault-block-corrupt` | sur le nœud : un bloc chiffré ne correspond plus à son identifiant (disque abîmé ?) ; il n'est pas servi, et n'est pas réparé automatiquement (niveau `error`) | `dismiss` |
| `vault-key-retired` | le nœud refuse la clé courante de cet appareil : une clé plus récente existe, à recevoir d'un appareil de confiance en connexion directe | — |
| `vault-unreadable` | des entrées du nœud sont scellées avec une clé que cet appareil n'a pas | — |
| `no-recovery-sheet` | un nœud garde ce dossier, mais aucune fiche de secours ne couvre sa clé courante | `recovery-sheet` |
| `restore-pending` | restauration commencée : ce nœud n'a pas encore accepté cet appareil | — |
| `mobile-data-cap` | plafond mensuel de données mobiles atteint, sur données mobiles : plus rien ne s'échange avant le mois suivant ou un réseau non facturé | — |
| `problems-truncated` | seulement chez un autre appareil : sa liste dépassait 200 problèmes ; `message` donne le nombre omis | — |

## Dossiers

| Route | Corps | Effet |
|---|---|---|
| `POST /folders` | `{"id", "path", "label"?, "type"?, "devices"?, "ignore"?, "network"?, "mobileMaxFileSize"?}` | ajoute un dossier ; pour un dossier proposé, même ignoré, `devices` et `label` reprennent ceux de la proposition |
| `POST /offered/{id}/ignore` | aucun | ne propose plus ce dossier ici, y compris après un redémarrage (`ignored_folders` dans la configuration) ; `POST /folders` l'accepte encore |
| `DELETE /folders/{id}` | — | arrête la synchronisation ; les fichiers restent |
| `POST /folders/{id}/rescan` | — | rescan immédiat |
| `POST /folders/{id}/confirm-deletions` | — | applique la suppression massive en attente |
| `POST /folders/{id}/pause`, `…/resume` | — | suspend ou reprend |
| `POST /folders/{id}/devices` | `{"device"}` | partage le dossier avec un appareil |
| `DELETE /folders/{id}/devices/{device}` | — | retire le partage |
| `POST /folders/{id}/rotate-key` | — | crée une nouvelle génération de clé, la transmet aux appareils de confiance et scelle tout de nouveau pour les nœuds ; répond `{"generation"}` |
| `POST /folders/{id}/network` | `{"network"?, "mobileMaxFileSize"?}` | politique réseau : `any` (défaut) ou `wifi-only`, et taille maximale par fichier en données mobiles (octets, 0 : aucune). Sans `network` mais avec `mobileMaxFileSize`, la politique ne change pas |
| `GET /folders/{id}/conflicts` | — | copies de conflit du dossier : `name` (la copie), `original`, `size`, `modified`, `by` (appareil auteur de la version perdante, lu dans le nom de la copie), `originalExists`, `originalSize`, `originalModified`, `originalBy` |
| `GET /folders/{id}/files?after=NOM&limit=N` | — | fichiers locaux par ordre de nom, à partir de celui qui suit `after` (`limit` : 200 par défaut, 1 000 au plus). Répond `{"files", "next"?}` ; chaque fichier a `name`, `size`, `modified`, `trusted` et `untrusted` : les appareils de confiance et les nœuds non fiables qui en ont annoncé exactement ce contenu, dans cette version ou une plus récente |
| `GET /folders/{id}/backup` | — | résumé de sauvegarde : `files`, `bytes`, `onTrusted` (sur au moins un appareil de confiance), `onNodesOnly` (sur des nœuds non fiables seulement), `nowhere` et `nowhereBytes` (nulle part ailleurs) |

Le compteur de copies se fonde sur les index reçus : une copie annoncée par un appareil
aujourd'hui déconnecté compte encore, une copie en cours de transfert pas encore.

Un dossier de type `vault` (coffre d'un nœud non fiable, sans `path`) se crée de lui-même quand un
appareil de confiance en partage un avec un nœud qui se sait non fiable ; le retirer garde ses
entrées et ses blocs.

## Fiche de secours et restauration

| Route | Corps | Effet |
|---|---|---|
| `POST /recovery-sheet` | — | sur un appareil de confiance : nouvelle fiche pour les dossiers gardés par un nœud non fiable. Répond `{"text", "qr"?, "folders", "nodes", "created"}` ; le secret n'est gardé nulle part ailleurs que sur la fiche |
| `POST /restore` | `{"sheet", "dir"}` | restaure chaque dossier de la fiche dans `dir/<libellé>`, qui doit être vide ou absent, depuis les nœuds de la fiche. Répond `{"folders": {id: chemin}, "nodes"}` ; les fichiers arrivent ensuite |

## Conflits et avertissements

| Route | Corps | Effet |
|---|---|---|
| `POST /conflicts/resolve` | `{"folder", "name", "keep"}` | `name` est la copie de conflit ; `keep` vaut `original`, `conflict` ou `both`. Ce qui est écarté va dans la corbeille ; `both` renomme la copie sans le marqueur de conflit. Répond `{"kept"}` |
| `POST /problems/dismiss` | `{"kind", "folder"?, "device"?, "source"?}` | efface les avertissements déjà lus de ce type ; répond `{"removed"}`. Avec `source`, ceux de cet appareil-là : la demande lui est transmise, directement ou par un appareil de confiance connecté (erreur si aucun chemin), et ils disparaissent ici aussitôt |

## Appareils et appairage

| Route | Corps | Effet |
|---|---|---|
| `POST /devices` | `{"id", "name"?, "addresses"?, "trust"?}` | déclare un appareil à la main |
| `DELETE /devices/{id}` | — | révoque l'appareil : la révocation signée est transmise à tout le groupe |
| `POST /pairing` | `{"kind"?, "trust"?, "folders"?}` | crée un jeton : `kind` vaut `pair` (défaut, cet appareil invite) ou `join` (cet appareil, sans caméra, demande à être adopté). Répond `{"kind", "payload", "expires", "qr": {"size", "rows"}, "svg"}` ; `rows` est la matrice du QR code, une chaîne de `0` et `1` par ligne, zone de silence comprise |
| `DELETE /pairing` | — | annule les jetons en cours |
| `POST /pairing/use` | `{"payload"}` | utilise la chaîne `hlekkr://pair?…` d'un autre appareil ; répond `{"device", "name", "trust", "selfTrust", "already"}` |
| `POST /pairing/adopt` | `{"payload", "trust"?, "folders"?}` | adopte l'appareil qui a affiché `hlekkr://join?…` |

Un jeton vaut 5 minutes et ne sert qu'une fois ; une tentative avec un mauvais jeton ne le
consomme pas. `trust` vaut `trusted` (défaut) ou `untrusted`. Un appareil non fiable qui reçoit
des dossiers les garde en coffres chiffrés. La construction est décrite dans `docs/CRYPTO.md` §4
et §5.

## Réseau (téléphone)

Un démon Linux ne signale jamais de réseau : tous ses dossiers se synchronisent sur tout réseau.
L'application Android appelle ces routes par `mobile.Call`.

| Route | Corps | Effet |
|---|---|---|
| `POST /network` | `{"network", "addresses"?}` | réseau actuel : `unmetered` (Wi-Fi non facturé), `metered` (données mobiles, ou Wi-Fi facturé) ou `none`, et les adresses de l'appareil sur ce réseau (ce qu'annoncent ses codes d'appairage). Sur `metered`, les dossiers `wifi-only` n'échangent plus rien ; les pairs gardent ce qu'ils en savent ; les autres n'échangent que les fichiers sous leur `mobileMaxFileSize`, et plus rien une fois le plafond mensuel atteint. À chaque changement, les sessions ouvertes sont fermées et tous les appareils rappelés |
| `POST /discovered` | `{"device", "host", "port"}` | un appareil connu trouvé sur le réseau local par la découverte du système (`NsdManager`) |
| `POST /mobile-data` | `{"cap"}` | plafond mensuel de données mobiles en octets (0 : aucun) ; répond comme `mobileData` de l'état. Au-delà, tous les dossiers sont retenus sur données mobiles (D33) |
| `GET /exchanged` | — | `{"done", "reason", "transfer"}` : `done` quand aucun dossier n'est en cours d'analyse, qu'aucun appareil connecté ne peut plus rien fournir et que chacun a tout ce qui est local et qu'il prendrait (synchronisation en arrière-plan). Sont laissés de côté les fichiers retenus par une limite de taille, ici ou chez le pair, ce qu'un pair en envoi seul ne prend jamais et les changements locaux d'un dossier en réception seule. `transfer` : des fichiers restent à recevoir d'un appareil joint ou à lui faire parvenir |

## Événements

Chaque événement a `id` (croissant), `type`, `time`, et selon le cas `folder`, `name`,
`device`, `message`, `data`. Types :

- démon : `started` ;
- dossiers : `folder-added`, `folder-removed`, `folder-paused`, `folder-resumed`,
  `folder-devices-changed`, `folder-offered`, `folder-offer-ignored`, `folder-state`, `folder-error`, `watch-error` ;
- synchronisation : `local-index-changed`, `item-synced`, `remote-entry-rejected`, `conflict`,
  `conflict-resolved`, `file-error`, `mass-deletion-pending`, `mass-deletion-confirmed` ;
- réseau : `network-changed` (`message` : le réseau), `folder-network` (`message` : la
  politique, ou la nouvelle taille maximale en données mobiles), `mobile-data-cap` (`message` :
  le nouveau plafond mensuel) ;
- appareils : `device-added`, `device-connected`, `device-disconnected`, `device-rejected`,
  `unexpected-peer`, `protocol-incompatible`, `pairing-created`, `device-paired`,
  `pairing-refused`, `device-introduced`, `device-revoked`, `self-revoked`,
  `untrusted-statement`, `statement-rejected` ;
- clés : `folder-key-received`, `folder-key-conflict`, `folder-key-rejected`,
  `key-rotation-needed`, `key-rotated` ;
- pivot : `hub-unreachable`, `ddns-failed` ;
- groupe : `remote-problems` (`device` : l'appareil dont la liste de problèmes a changé,
  `message` : leur nombre) ;
- nœud non fiable, côté appareil de confiance : `vault-tampered`, `vault-unreadable`,
  `vault-purge-requested`, `recovery-sheet-created`, `restore-started`,
  `restore-node-accepted` ;
- nœud non fiable, côté nœud : `vault-updated`, `vault-entry-refused`, `vault-purged`,
  `vault-block-corrupt`, `device-restored`.

Le démon envoie aussi une notification de bureau (`notify-send`) pour chaque nouveau problème
présent deux contrôles de suite, et pour les appairages et révocations (option
`-notify-command`, vide pour désactiver).
