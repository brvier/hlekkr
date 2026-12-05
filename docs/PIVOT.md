# Nœud pivot

Le pivot est un appareil toujours allumé, joignable depuis l'extérieur : en général un
Raspberry Pi à la maison. Les appareils qui ne se joignent pas directement (un téléphone en 4G et
l'ordinateur de la maison, par exemple) passent par lui. C'est un pair complet : il garde une
copie de chaque dossier qu'on lui partage, et chaque appareil se synchronise avec lui comme avec
n'importe quel autre.

C'est le même programme que sur un ordinateur, avec `hub = true` dans sa configuration. Un pivot
peut être de confiance (le Pi de la maison, qui voit les fichiers en clair) ou non fiable (une
machine louée, qui ne voit que du chiffré : `docs/NOEUD-NON-FIABLE.md`).

## Installation sur le Pi (linux/arm64)

Sur une machine de développement :

```sh
make build-arm64          # bin/linux-arm64/hlekkrd et hlekkrctl, sans cgo
scp bin/linux-arm64/* packaging/hlekkrd.service pi@pi.local:
```

Sur le Pi :

```sh
sudo install -m755 hlekkrd hlekkrctl /usr/local/bin/
sed 's|/usr/bin/hlekkrd|/usr/local/bin/hlekkrd|' hlekkrd.service > ~/.config/systemd/user/hlekkrd.service
sudo loginctl enable-linger "$USER"     # le service tourne sans session ouverte
systemctl --user daemon-reload
systemctl --user enable --now hlekkrd
```

Sur Arch Linux ARM, `packaging/arch/PKGBUILD` accepte aussi `aarch64` (Go est alors nécessaire
sur le Pi).

## Configuration

`~/.config/hlekkr/config.toml` sur le Pi :

```toml
[device]
name = "pivot"
listen = [":22100"]                       # IPv6 et IPv4, toutes les interfaces
hub = true
public_address = "maison.example.net:22100"
ddns_command = "/home/pi/bin/maj-dns"     # facultatif, voir plus bas
ddns_interval = "10m"
```

- `public_address` est le nom (ou l'adresse) et le port par lesquels on joint le pivot depuis
  l'extérieur. Le pivot l'annonce à chaque appareil à l'ouverture de chaque session, et la met
  dans les QR codes d'appairage (`hub=`). Un appareil essaie d'abord les adresses locales, puis
  celles trouvées sur le réseau local, puis l'adresse publique ; une adresse locale qui ne répond
  pas (téléphone hors de la maison) ne retarde pas l'adresse publique de plus de 300 ms.
- Modifier la configuration demande de redémarrer le service.

Appairer le Pi : il n'a ni écran ni caméra. Depuis une session SSH, `hlekkrctl join` affiche un
QR code dans le terminal et une chaîne `hlekkr://join?…` ; un membre du groupe l'adopte (panneau,
ou `hlekkrctl adopt <chaîne>`).

## Ouvrir le port

Une seule ouverture : le port TCP choisi (22100 par défaut) vers le Pi. Rien d'autre n'écoute.

### IPv4 : redirection de port

La box partage une adresse IPv4 publique entre tous les appareils de la maison (NAT). Dans son
interface, créer une redirection TCP du port externe 22100 vers l'adresse locale du Pi, port
22100. Donner au Pi une adresse locale fixe (bail DHCP statique dans la box) pour que la
redirection reste valable.

Partage d'adresse par le fournisseur (CGNAT) : si l'adresse « WAN » affichée par la box est dans
`100.64.0.0/10`, ou si elle diffère de celle que voit l'extérieur, aucune connexion IPv4 entrante
n'est possible. Il reste l'IPv6, ou un pivot hors de la maison (machine louée, non fiable).

### IPv6 : règle de pare-feu

En IPv6, le Pi a sa propre adresse publique ; il n'y a pas de redirection, mais le pare-feu de
la box bloque en général les connexions entrantes. Autoriser le TCP 22100 vers l'adresse IPv6 du
Pi.

Prendre l'adresse stable du Pi, pas une adresse temporaire (extensions de confidentialité) :

```sh
ip -6 addr show scope global -temporary
```

Le préfixe attribué par le fournisseur peut changer : l'enregistrement DNS doit alors suivre
(DNS dynamique, ci-dessous), et la règle de la box aussi si elle porte sur l'adresse complète
(certaines box acceptent une règle sur l'identifiant d'interface seul).

### Nom DNS

Un enregistrement `A` (adresse IPv4 publique de la box) et un `AAAA` (adresse IPv6 du Pi) pour le
même nom. Les appareils essaient les deux familles.

## DNS dynamique

`ddns_command` est passée à `/bin/sh -c` au démarrage du service puis toutes les `ddns_interval`
(10 min par défaut). Aucun fournisseur n'est intégré : la commande est la vôtre, en général un
appel à l'adresse de mise à jour de votre fournisseur DNS. Règles :

- code de sortie 0 en cas de succès ; la commande doit pouvoir être relancée sans dommage ;
- 1 min au plus ; au-delà, elle est arrêtée ;
- en cas d'échec, la dernière ligne de sa sortie est affichée dans `hlekkrctl status` ; deux
  échecs de suite produisent le problème « mise à jour du DNS dynamique en échec ».

Exemple de squelette (adresse de mise à jour et identifiants à remplacer selon le fournisseur) :

```sh
#!/bin/sh
set -eu
ip6=$(ip -6 addr show dev eth0 scope global -temporary | awk '/inet6/ { sub("/.*", "", $2); print $2; exit }')
curl -fsS --max-time 30 -u 'IDENTIFIANT:MOT-DE-PASSE' \
  "https://FOURNISSEUR/update?hostname=maison.example.net&myipv6=$ip6"
```

## Vérifier

Sur le Pi :

```console
$ hlekkrctl status
État : à jour
Appareil : pivot (…)
Dossiers : 2, appareils connectés : 2/3
Pivot : adresse publique maison.example.net:22100
  auto-test : réussi (2026-12-03 22:10:04)
  dernière connexion depuis l'extérieur : 2026-12-03 21:58:31
DNS dynamique : mis à jour (2026-12-03 22:09:58)
```

- **Auto-test** : toutes les 10 minutes, le pivot se connecte à sa propre adresse publique et
  doit s'y trouver lui-même. Il vérifie ainsi le nom, le port et que c'est bien lui qui répond (et
  pas un autre appareil vers lequel pointerait la redirection).
- Ce test, fait de l'intérieur, ne suit pas toujours le chemin d'un client extérieur : en IPv6, la
  connexion à sa propre adresse ne traverse pas le pare-feu de la box ; en IPv4, elle dépend de
  la capacité de la box à renvoyer vers l'intérieur une connexion à sa propre adresse. **Seule une
  connexion venue de l'extérieur prouve que le port est ouvert** : « dernière connexion depuis
  l'extérieur » indique la dernière session ouverte par un appareil connu depuis une adresse non
  locale.
- Le problème « pivot injoignable à son adresse publique » apparaît après deux auto-tests ratés
  de suite, sauf si un appareil s'est connecté depuis l'extérieur dans l'heure.
- Pour tester à la main depuis l'extérieur (téléphone en 4G avec un client SSH, machine d'un
  proche) : `nc -vz maison.example.net 22100` doit répondre que le port est ouvert.

Sans écran, le pivot n'est pas surveillé sur place : ses problèmes (celui-ci, un disque absent,
un fichier en erreur…) s'affichent aussi sur les appareils de confiance connectés, dans
`hlekkrctl status`, le panneau et le téléphone, sous son nom, avec une notification de bureau.
Ses avertissements à effacer s'effacent de là : `hlekkrctl dismiss TYPE --source pivot`.

## Ce que voit quelqu'un d'autre

Le port public est la seule surface exposée. Un inconnu qui s'y connecte :

- n'obtient pas un octet s'il ne commence pas par le préambule de 32 octets, calculé à partir de
  l'identifiant du pivot (`docs/CRYPTO.md` §2) : sans cet identifiant, pas même la poignée de
  main TLS ; la connexion est fermée ;
- s'il connaît l'identifiant, il doit encore parler TLS 1.3 avec l'échange de clés hybride
  post-quantique `X25519MLKEM768` (pas de repli) ; avec un certificat quelconque, il termine la
  poignée de main, lit un certificat auto-signé sans aucun nom, puis n'obtient plus rien et est
  déconnecté au bout de 10 s : le pivot attend que le client prouve son identité avant de
  révéler la sienne ;
- un balayage de port avec détection de service (`nmap -sV`) voit `unknown` ;
- au-delà de 10 connexions d'une même adresse (renouvelées d'une toutes les 2 s) ou de 4
  poignées de main simultanées, la connexion est fermée avant toute lecture. Le nombre de
  connexions ainsi refusées apparaît dans `hlekkrctl status`.

Ce qu'il apprend malgré tout : qu'un port TCP est ouvert. Celui qui connaît l'identifiant du
pivot (un appareil du groupe, ou qui a vu un code d'appairage) apprend en plus la clé publique
Ed25519 de son certificat, stable d'un redémarrage à l'autre ; la clé ML-DSA n'est jamais
montrée avant que le client ait prouvé son identité.
