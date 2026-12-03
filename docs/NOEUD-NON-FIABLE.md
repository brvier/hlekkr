# Nœud non fiable et fiche de secours

Un nœud non fiable est une machine à laquelle on confie ses dossiers **sans lui confier leur
contenu** : un serveur loué, une machine chez un ami, un pivot hors de la maison. Il garde une
copie chiffrée de chaque dossier qu'on lui partage, la transmet aux appareils de confiance, et ne
peut rien en lire : ni les noms des fichiers, ni leur contenu, ni l'arborescence.

Construction et limites exactes : `docs/CRYPTO.md` §6. Décisions : `docs/DECISIONS.md` D20 à D24.

## À quoi il sert

- **Relais** : deux appareils de confiance qui ne se joignent jamais directement (un téléphone en
  4G, un portable qui n'écoute pas) se synchronisent par lui. Il conserve les changements de l'un
  jusqu'à ce que l'autre les prenne.
- **Sauvegarde hors de la maison** : avec la fiche de secours, un appareil neuf restaure tout
  depuis ce nœud seul, même si tous les autres appareils sont perdus.

## Mise en place

Sur le nœud (même programme que partout, sans configuration particulière) :

```sh
nœud$ hlekkrctl join                  # affiche une chaîne hlekkr://join?…
```

Sur un appareil de confiance, adopter le nœud comme **non fiable** en lui confiant des dossiers :

```sh
portable$ hlekkrctl adopt 'hlekkr://join?…' --trust untrusted --folder docs
```

Le nœud apprend qu'il est non fiable par l'annonce signée du groupe, et garde aussitôt `docs` en
**coffre chiffré** : `hlekkrctl folders` y montre le dossier de type `vault`, et
`hlekkrctl folder docs` le nombre d'entrées et de blocs, sans un nom de fichier. Un autre appareil
de confiance du groupe le partage à son tour avec `hlekkrctl folder share docs <nœud>`.

Sur les appareils de confiance, `hlekkrctl folder docs` liste les nœuds qui gardent le dossier, et
les altérations détectées s'il y en a.

## Ce que le nœud voit, et ce qu'il ne voit pas

Il ne voit pas : les noms, les contenus, l'arborescence, les libellés des dossiers, les clés.

Il voit : l'identifiant de chaque dossier (choisissez-le neutre : `docs` plutôt que
`declarations-impots`), les identifiants des appareils, le nombre d'entrées, la taille de chaque
fichier (un bloc chiffré fait exactement 16 octets de plus que le bloc en clair), quels fichiers
partagent des blocs identiques, l'heure des changements, et quel appareil les envoie.

## Ce qui est vérifié

Chaque entrée et chaque bloc que le nœud renvoie est vérifié par l'appareil de confiance avant
d'être utilisé. Une entrée ou un bloc altéré, deux entrées échangées, une ancienne version
présentée à la place de la nouvelle, une suppression inventée : rien n'est appliqué, et le
problème « données altérées par un nœud non fiable » apparaît dans `hlekkrctl status`, le panneau
et une notification. Il reste affiché jusqu'à `hlekkrctl dismiss vault-tampered`.

Le nœud ne peut pas non plus ajouter ni révoquer d'appareil : ses déclarations sont ignorées et
signalées.

Ce qu'un nœud malveillant **peut** faire : ne plus rien renvoyer, ou retenir certains
changements. Les appareils de confiance qui se joignent directement ne dépendent pas de lui.

Un nœud honnête dont le disque abîme un bloc refuse de le servir et l'affiche en erreur
(« bloc chiffré abîmé sur le disque de ce nœud ») : surveillez l'état du nœud lui-même, pas
seulement celui des appareils de confiance. Le bloc n'est pas réparé automatiquement ; une
restauration depuis ce seul nœud n'aurait pas le fichier concerné.

## Fiche de secours

La fiche contient les clés des dossiers gardés par des nœuds non fiables, les nœuds et leurs
adresses, et un secret de restauration. Avec elle et **un seul** de ces nœuds, un appareil neuf
restaure tous ces dossiers, à l'identique.

Tant qu'aucune fiche ne couvre la clé courante d'un dossier gardé par un nœud, l'avertissement
« fiche de secours à imprimer » reste affiché. Pour en produire une, sur un appareil de
confiance :

```sh
hlekkrctl recovery-sheet > fiche.txt
```

Imprimez `fiche.txt` (texte et QR code), rangez la feuille hors ligne, puis **effacez le
fichier**. Qui lit la fiche peut lire les dossiers : elle se garde comme une clé de coffre. Après
un renouvellement de clé (`hlekkrctl rotate-key`), l'avertissement revient : imprimez une nouvelle
fiche. Les anciennes fiches restent valables pour les anciennes clés.

## Restaurer

Sur un appareil neuf, installé et démarré, avec la fiche retapée ou scannée dans un fichier (la
casse, les espaces et les retours à la ligne n'ont pas d'importance) :

```sh
hlekkrctl restore fiche.txt ~/Restauration
hlekkrctl status                      # « restauration en attente » tant qu'un nœud ne l'a pas acceptée
```

Chaque dossier est restauré dans `~/Restauration/<libellé>`, qui doit être vide ou absent : la
restauration n'écrit jamais par-dessus des fichiers. Les fichiers arrivent à mesure que le nœud
les envoie, avec leurs droits et leurs dates.

L'appareil restauré est de confiance pour le nœud seulement ; pour qu'il rejoigne le groupe,
appairez-le ensuite normalement avec un appareil du groupe.

## Renouveler une clé

`hlekkrctl rotate-key docs` crée une nouvelle clé, la transmet aux appareils de confiance
connectés, et scelle tout de nouveau pour les nœuds. Quand plus aucun appareil n'a besoin de
l'ancienne, le nœud l'oublie, ainsi que tout ce qu'elle chiffrait.

Limite : une clé ne passe qu'entre appareils de confiance **directement** connectés. Un appareil
qui ne joint le groupe que par le nœud ne reçoit pas la nouvelle clé ; il affiche « clé de
dossier refusée par un nœud non fiable » quand le nœud a oublié l'ancienne. Il suffit qu'il
rencontre une fois un autre appareil de confiance (même réseau local, ou pivot de confiance).

## Fichiers sur le nœud

| Fichier | Contenu |
|---|---|
| `~/.local/state/hlekkr/index/<dossier>.db` | entrées scellées et leurs enveloppes |
| `~/.local/state/hlekkr/vault/<dossier>/blocks/` | blocs chiffrés, un fichier par bloc |

Retirer un coffre (`hlekkrctl folder remove <dossier>`) ne supprime ni ses entrées ni ses blocs.
