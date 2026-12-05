# Application Android

L'application embarque le même cœur que le démon Linux : mêmes dossiers, même appairage, même
chiffrement. Elle ne garde aucune connexion ouverte en permanence : elle se réveille quand une
photo est prise, et toutes les 15 minutes pour recevoir, échange ce qu'il y a à échanger, et se
rendort.

Elle sauvegarde les photos du téléphone et synchronise d'autres dossiers dans les deux sens, en
réception seule ou en envoi seul.

## Installer

L'application n'est pas sur le Play Store : elle demande l'accès à tous les fichiers, que le
Play Store réserve à quelques catégories d'applications.

```sh
make android-apk        # cœur Go (AAR) puis APK de debug
adb install -r android/app/build/outputs/apk/debug/app-debug.apk
```

Android 11 ou plus récent. Il faut le SDK Android et le NDK (voir `CLAUDE.md`, section
Environnement).

Au premier lancement, onglet **Réglages** :

- **Accès aux fichiers** : nécessaire pour lire `DCIM/Camera` et tout dossier synchronisé ;
- **Optimisation de la batterie** : à désactiver pour cette application, sinon Android retarde ou
  interdit les envois en arrière-plan ;
- **Notifications** : une notification « Synchronisation en cours » s'affiche pendant un
  transfert en arrière-plan, et seulement pendant celui-ci. Un réveil qui ne trouve rien à
  échanger ne se voit pas.

## Appairer avec le pivot ou un ordinateur

Sur l'ordinateur ou le pivot :

```sh
hlekkrctl pair --trust trusted
```

Sur le téléphone, onglet **Appareils**, « Ajouter un appareil », puis « Scanner un code ». On
peut aussi coller la chaîne `hlekkr://pair?…`, ou ouvrir ce lien sur le téléphone : l'écran
d'appairage s'ouvre avec la chaîne déjà remplie, et « Rejoindre » appaire. Le code vaut
5 minutes et ne sert qu'une fois.

Le téléphone n'écoute pas : c'est toujours lui qui appelle. Un ordinateur derrière un pare-feu
(ufw sur Omarchy) ne le laisse entrer que si son port est ouvert, de préférence au seul réseau
local : `sudo ufw allow from 192.168.1.0/24 to any app hlekkr`. Avec un pivot, rien à ouvrir
sur les ordinateurs. Entre ordinateurs d'un même réseau, rien à ouvrir non plus
(`docs/PROTOCOL.md`, traversée des pare-feu).

Pour ajouter un appareil depuis le téléphone, le même écran affiche un code, en choisissant le
niveau de confiance (de confiance, ou nœud non fiable qui ne voit que du chiffré) et les
dossiers à partager.

## Sauvegarder les photos

Onglet **Dossiers**, « Sauvegarder les photos » : cochez les appareils qui recevront les photos,
puis confirmez. Le dossier `DCIM/Camera` est alors envoyé, sans jamais rien recevoir ni
supprimer sur le téléphone (envoi seul).

Sur l'appareil qui reçoit, le dossier apparaît comme proposé (`hlekkrctl status`) ; on l'accepte
en réception seule :

```sh
hlekkrctl folder add photos-xxxxxxx ~/Photos/Téléphone --type receiveonly
```

Ensuite, chaque photo ou vidéo prise part d'elle-même, sans ouvrir l'application, en général
quelques secondes après la prise.

Par défaut, une photo part aussi en données mobiles, mais un fichier de plus de 25 Mo (une
vidéo) attend le Wi-Fi : voir « Données mobiles » ci-dessous.

## Recevoir des dossiers

Un dossier partagé avec le téléphone depuis un autre appareil apparaît comme proposé, dans les
onglets **État** et **Dossiers**. « Accepter » ouvre un formulaire :

- **dossier sur ce téléphone** : par défaut à la racine du stockage partagé, sous le nom du
  dossier (`/storage/emulated/0/Documents` pour « Documents ») ; s'il existe déjà, son contenu
  est fusionné avec celui des autres appareils ;
- **sens** : envoi et réception (par défaut), réception seule (les changements faits sur le
  téléphone ne partent pas ; ils sont comptés dans le détail du dossier), ou envoi seul ;
- **réseau** : voir ci-dessous.

« Nouveau dossier », en bas de l'onglet Dossiers, partage un dossier du téléphone avec les
appareils choisis ; ils le voient proposé à leur tour.

Les fichiers arrivent au réveil suivant, au plus 15 minutes après leur modification ailleurs,
même écran éteint et téléphone en veille profonde, ou tout de suite avec « Synchroniser
maintenant ». Ce délai suppose l'exemption d'optimisation de la batterie : sans elle, Android
peut retarder le réveil et couper le réseau en veille.

## Données mobiles

Un Wi-Fi facturé (partage de connexion d'un autre téléphone) compte comme des données mobiles.
Dans le détail de chaque dossier, section **Réseau** :

- **Wi-Fi seulement** : rien ne s'échange en données mobiles ; le dossier affiche « En attente du
  Wi-Fi » ;
- sinon, **taille maximale par fichier en données mobiles** (sans limite, 5, 25 ou 100 Mo) : les
  fichiers plus gros attendent le Wi-Fi, dans les deux sens, et le dossier l'indique (« 1
  fichier(s) de plus de 25 Mo attendent le Wi-Fi »). Les autres appareils le savent et ne
  réclament pas ces fichiers au téléphone en attendant.

Onglet **Réglages**, **Données mobiles** : ce que l'application a échangé ce mois-ci hors Wi-Fi,
et un **plafond mensuel** facultatif. Une fois atteint, plus rien ne s'échange en données mobiles
jusqu'au mois suivant (« Plafond mensuel de données mobiles atteint » dans l'onglet État) ; le
Wi-Fi n'est ni compté ni bloqué. Le compte est celui de l'application, pas celui de l'opérateur,
et le plafond peut être dépassé de ce qui était en cours de transfert (quelques Mo).

## Conflits et erreurs

Quand un fichier a été modifié à deux endroits avant que les appareils ne se parlent, les deux
versions sont gardées : la plus récente sous le nom du fichier, l'autre en copie de conflit. Le
détail du dossier montre chaque conflit, avec la taille, la date et l'appareil de chaque
version, et trois choix : **garder le fichier**, **garder la copie** ou **garder les deux** (la
copie perd alors son marqueur de conflit). La version écartée va dans la corbeille du dossier
(`.hlekkr/trash/`), jamais supprimée.

Le même écran liste les fichiers en erreur (nom refusé par le téléphone, droits, stockage
plein…), avec le message et depuis quand. Un nom avec `" * : < > ? \ |`, permis sous Linux, ne
peut pas exister sur le stockage du téléphone : renommez le fichier sur l'autre appareil.
L'écran montre aussi les suppressions massives qui attendent votre confirmation. Dans l'onglet
État, un problème lié à un dossier a un bouton **Ouvrir le dossier**.

## Savoir ce qui est sauvegardé

Le détail du dossier indique pour chaque photo « Sauvegardée sur N appareils », en précisant
combien sont des nœuds non fiables (ils gardent une copie chiffrée, utile avec la fiche de
secours). Le résumé en tête compte les photos :

- sur au moins un appareil de confiance ;
- sur des nœuds non fiables seulement ;
- **nulle part ailleurs** : celles-là n'existent que sur ce téléphone.

Un appareil compte quand il a annoncé avoir exactement ce contenu : une copie en cours de
transfert ne compte pas encore, et une copie déjà reçue compte même si l'appareil est éteint.

## Fiche de secours

Onglet **Réglages** : « Créer une fiche » affiche la fiche de secours des dossiers gardés par un
nœud non fiable (texte et QR code), à imprimer et ranger hors ligne. « Restaurer depuis une
fiche » scanne ou colle une fiche, puis restaure chaque dossier dans un sous-dossier vide.
Voir `docs/NOEUD-NON-FIABLE.md`.

## Licences

Onglet **Réglages**, **Licences** : la licence de l'application (MIT) et celles des composants
qu'elle contient, cœur Go et bibliothèques Android, avec leurs textes.

## Ce que l'application ne fait pas

- Recevoir en direct : un changement fait ailleurs arrive au réveil suivant, pas à la seconde,
  sauf application ouverte (« Synchroniser maintenant »).
- Annoncer le téléphone sur le réseau local : c'est le téléphone qui appelle les autres ; il
  trouve ceux du réseau local tant qu'il est ouvert ou qu'il synchronise.
- Les secrets du téléphone (clé d'appareil, clés de dossier) sont chiffrés par une clé du
  Keystore Android, propre à l'application et non exportable (`docs/CRYPTO.md` §1) ; ils sont
  exclus des sauvegardes Android. Désinstaller l'application les efface : l'appareil devra être
  appairé de nouveau.
