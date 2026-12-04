# Application Android

L'application embarque le même cœur que le démon Linux : mêmes dossiers, même appairage, même
chiffrement. Elle ne garde aucune connexion ouverte en permanence : elle se réveille quand une
photo est prise, envoie, et se rendort.

Phase 5 (état actuel) : sauvegarde des photos du téléphone vers vos autres appareils. La
réception de fichiers sur le téléphone (dossiers en envoi et réception) arrive en phase 6.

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
  transfert en arrière-plan, et seulement pendant celui-ci.

## Appairer avec le pivot ou un ordinateur

Sur l'ordinateur ou le pivot :

```sh
hlekkrctl pair --trust trusted
```

Sur le téléphone, onglet **Appareils**, « Ajouter un appareil », puis « Scanner un code ». On
peut aussi coller la chaîne `hlekkr://pair?…`, ou ouvrir ce lien sur le téléphone : l'écran
d'appairage s'ouvre avec la chaîne déjà remplie, et « Rejoindre » appaire. Le code vaut
5 minutes et ne sert qu'une fois.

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

### Wi-Fi seulement

Coché par défaut : sur données mobiles, les photos attendent le prochain Wi-Fi, et le dossier
affiche « En attente du Wi-Fi ». Un Wi-Fi facturé (partage de connexion) compte comme des
données mobiles. Décochez-le dans le détail du dossier pour envoyer aussi en 4G ou 5G ; la
taille maximale par fichier et le plafond mensuel en données mobiles arrivent en phase 6.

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

## Ce que l'application ne fait pas (encore)

- Recevoir des fichiers : phase 6 (réveil toutes les 15 minutes, dossiers en envoi et réception).
- Annoncer le téléphone sur le réseau local : c'est le téléphone qui appelle les autres ; il
  trouve ceux du réseau local tant qu'il est ouvert ou qu'il synchronise.
- Les secrets du téléphone (clé d'appareil, clés de dossier) sont chiffrés par une clé du
  Keystore Android, propre à l'application et non exportable (`docs/CRYPTO.md` §1) ; ils sont
  exclus des sauvegardes Android. Désinstaller l'application les efface : l'appareil devra être
  appairé de nouveau.
