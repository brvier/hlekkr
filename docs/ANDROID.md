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

Au premier lancement, l'accueil liste les autorisations qui manquent, chacune avec son
bouton **Autoriser** ; les **Réglages** les montrent toutes avec leur état, en une seule ligne
« Tout est autorisé » quand rien ne manque :

- **Accès aux fichiers** : nécessaire pour lire `DCIM/Camera` et tout dossier synchronisé ;
  l'application le redemande là où il bloque (accepter un dossier, sauvegarder les photos) ;
- **Activité en arrière-plan** (exemption d'optimisation de la batterie) : sans elle, Android
  retarde ou interdit les envois en arrière-plan ;
- **Notifications** : une notification « Synchronisation en cours » s'affiche pendant un
  transfert en arrière-plan, et seulement pendant celui-ci. Un réveil qui ne trouve rien à
  échanger ne se voit pas.

## L'accueil

Un seul écran, de haut en bas :

- l'**état** en une phrase (« Tout est à jour », « Synchronisation en cours »…) au centre d'un
  cercle de runes, qui tourne pendant un transfert ;
- les **problèmes** à régler, chacun avec son action ;
- les **dossiers**, ceux qu'un autre appareil propose et ceux qu'on a ignorés ;
- les **appareils**, les trois premiers, connectés d'abord, et **Tout voir →** pour les autres.

Le bouton **+** en haut ajoute un appareil, un dossier ou la sauvegarde des photos ; la roue dentée
ouvre les **Réglages** (ce téléphone, arrière-plan, données mobiles, autorisations, sécurité).
Tirer l'écran vers le bas lance une synchronisation. Les couleurs suivent le thème clair ou
sombre du téléphone.

## Appairer avec le pivot ou un ordinateur

Sur l'ordinateur ou le pivot :

```sh
hlekkrctl pair --trust trusted
```

Sur le téléphone, bouton **+** de l'accueil, **Ajouter un appareil**, puis **Scanner son code** :
dès que la caméra lit le code, le téléphone se connecte, et l'écran le montre (« Connexion à
PD4E-X3… », jusqu'à 30 secondes), puis le résultat : les dossiers que l'ordinateur propose, à
accepter tout de suite, ou la raison de l'échec en clair (code expiré ou déjà utilisé, appareil
injoignable) avec **Réessayer**. On peut aussi saisir ou coller la chaîne `hlekkr://pair?…`
(« Saisir ou coller le code »), ou ouvrir ce lien sur le téléphone : l'application demande alors
confirmation avant de rejoindre. Le code vaut 5 minutes et ne sert qu'une fois.

Le scanner lit aussi un code clair sur fond sombre (`hlekkrctl pair` dans un terminal clair), et
le code `hlekkr://join?…` d'un appareil sans écran (`hlekkrctl join`) : le téléphone l'ajoute
alors au groupe, en choisissant son niveau de confiance et les dossiers à lui confier.

Rien à ouvrir sur un ordinateur derrière un pare-feu (ufw sur Omarchy), s'il est sur le même
réseau local : pendant l'appairage, le téléphone s'annonce sur ce réseau, et l'ordinateur le
rappelle. Ensuite, sur un réseau où il trouve un appareil de son groupe, le téléphone s'annonce
tant que l'application tourne, et l'ordinateur l'appelle (`docs/PROTOCOL.md`, téléphones).
Ailleurs, il ne s'annonce pas : son identifiant ne circule pas sur les Wi-Fi publics.

Ouvrir le port (`sudo ufw allow from 192.168.1.0/24 to any app hlekkr`) ne sert plus que sur un
réseau qui ne relaie pas le multicast (Wi-Fi invité, isolation des clients). Hors du réseau
local, c'est le pivot qui relie le téléphone aux ordinateurs.

Pour qu'un autre appareil scanne le téléphone, **Ajouter un appareil**, **Montrer un code** :
choisir le niveau de confiance (de confiance, ou nœud non fiable qui ne voit que du chiffré) et
les dossiers à partager, puis **Afficher le code**. L'écran passe en pleine luminosité tant que
le code est affiché, avec le temps qui lui reste ; il annonce l'appareil qui l'a utilisé, et
quitter l'écran annule le code.

## Sauvegarder les photos

Bouton **+** de l'accueil, **Sauvegarder les photos** (aussi proposé dans la liste des dossiers
tant que les photos ne sont pas sauvegardées) : les appareils de confiance sont cochés
d'avance, décochez ceux qui ne doivent pas recevoir les photos, puis confirmez. Le dossier `DCIM/Camera` est alors envoyé, sans jamais rien recevoir ni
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

Un dossier partagé avec le téléphone depuis un autre appareil apparaît comme proposé dans la
liste des dossiers de l'accueil. **Accepter** montre ce qui sera fait, et un second
**Accepter** suffit ; chaque choix se change d'un geste :

- **emplacement** : par défaut à la racine du stockage partagé, sous le nom du dossier
  (« Stockage interne › Documents » pour « Documents ») ; **Modifier** permet de saisir un autre
  chemin ; s'il existe déjà, son contenu est fusionné avec celui des autres appareils ;
- **options** : le **sens**, envoi et réception (par défaut), réception seule (les changements
  faits sur le téléphone ne partent pas ; ils sont comptés dans le détail du dossier) ou envoi
  seul, et le **réseau** (voir ci-dessous).

Un dossier qu'on ne veut pas sur le téléphone : **Ne pas synchroniser sur ce téléphone**, sous le
bouton Accepter, puis **Ignorer**. Il n'est plus proposé, mais reste en bas de la liste des
dossiers, marqué « Ignoré » : le toucher permet encore de l'accepter. Un dossier que l'autre appareil cesse de
synchroniser n'est plus proposé non plus.

**Nouveau dossier**, dans le menu **+** de l'accueil, partage un dossier du téléphone
avec les appareils choisis ; ils le voient proposé à leur tour.

Les fichiers arrivent au réveil suivant, au plus 15 minutes après leur modification ailleurs,
même écran éteint et téléphone en veille profonde, ou tout de suite en tirant l'accueil
vers le bas. Ce délai suppose l'exemption d'optimisation de la batterie : sans elle, Android
peut retarder le réveil et couper le réseau en veille.

### Rester connecté

**Réglages › Arrière-plan › Rester connecté** garde le téléphone joignable entre deux réveils :
ce qui change sur les autres appareils arrive tout de suite, et un ordinateur qui reçoit les
photos n'attend plus le réveil suivant pour les prendre. Trois choix :

- **Non** (par défaut) : réveil toutes les 15 minutes, comme décrit ci-dessus ;
- **En Wi-Fi** : connecté tant que le réseau n'est pas facturé ; en données mobiles, la connexion
  s'arrête et reprend avec le Wi-Fi ;
- **Toujours** : connecté aussi en données mobiles. Les dossiers « Wi-Fi seulement » attendent
  toujours le Wi-Fi, et le plafond mensuel s'applique.

Une notification discrète, « Connecté à vos appareils », reste en bas du volet tant que l'option
agit ; Android l'impose. Le réveil toutes les 15 minutes continue à côté : il rescanne les
dossiers du téléphone et relance la connexion si Android l'a arrêtée. L'option consomme
davantage de batterie, et demande l'exemption d'optimisation de la batterie : sans elle,
Android peut refuser de la relancer en arrière-plan et couper le réseau en veille.

## Données mobiles

Un Wi-Fi facturé (partage de connexion d'un autre téléphone) compte comme des données mobiles.
Dans le détail de chaque dossier, la ligne **Réseau** résume la règle en une phrase ; la
toucher propose les choix en une seule liste :

- **Wi-Fi seulement** : rien ne s'échange en données mobiles ; le dossier affiche « En attente du
  Wi-Fi » ;
- **Wi-Fi, et données mobiles jusqu'à 5, 25 ou 100 Mo par fichier**, ou **sans limite** : les
  fichiers plus gros attendent le Wi-Fi, dans les deux sens, et le dossier l'indique (« 1 fichier
  de plus de 25 Mo attend le Wi-Fi »). Les autres appareils le savent et ne réclament pas ces
  fichiers au téléphone en attendant.

**Réglages**, **Données mobiles** : ce que l'application a échangé ce mois-ci hors Wi-Fi,
et le **plafond mensuel** facultatif, à choisir en touchant la ligne. Une fois atteint, plus rien ne s'échange en données mobiles
jusqu'au mois suivant (« Plafond mensuel de données mobiles atteint » sur l'accueil) ; le
Wi-Fi n'est ni compté ni bloqué. Le compte est celui de l'application, pas celui de l'opérateur,
et le plafond peut être dépassé de ce qui était en cours de transfert (quelques Mo).

## Conflits et erreurs

Quand un fichier a été modifié à deux endroits avant que les appareils ne se parlent, les deux
versions sont gardées : la plus récente sous le nom du fichier, l'autre en copie de conflit. Le
détail du dossier montre chaque conflit, avec la taille, la date et l'appareil de chaque
version, et trois choix : garder **le fichier**, **la copie** ou **les deux** (la copie perd
alors son marqueur de conflit). La version écartée va dans la corbeille du dossier
(`.hlekkr/trash/`), jamais supprimée.

Le même écran liste les fichiers en erreur (nom refusé par le téléphone, droits, stockage
plein…), avec le message et depuis quand. Un nom avec `" * : < > ? \ |`, permis sous Linux, ne
peut pas exister sur le stockage du téléphone : renommez le fichier sur l'autre appareil.
L'écran montre aussi les suppressions massives qui attendent votre confirmation. Sur
l'accueil, un problème lié à un dossier a un bouton **Ouvrir le dossier**, et la fiche de secours à
imprimer un bouton **Créer la fiche**. Suspendre le dossier est dans son menu ⋮ ; **Arrêter la
synchronisation**, avec confirmation, est aussi en bas de l'écran du dossier : le dossier quitte ce
téléphone seulement, ses fichiers restent ici et sur les autres appareils.

## Savoir ce qui est sauvegardé

Le détail du dossier liste, sous **Partagé avec**, les appareils avec qui il est partagé : leur
niveau de confiance et leur dernière connexion, comme dans la liste des appareils. La croix d'un
appareil arrête de le lui partager, après confirmation : il garde les fichiers qu'il a déjà, mais
ne reçoit plus rien de ce dossier depuis ce téléphone. Si un autre appareil le lui partage aussi,
il faut le retirer là-bas également. **Partager avec un appareil** l'ajoute à la liste.

Sur l'accueil, ou dans **Tout voir →**, toucher un appareil ouvre sa fiche : identifiant entier à copier,
adresses connues, dossiers que ce téléphone partage avec lui (la croix arrête d'en partager un,
**Partager un dossier** en ajoute un), et **Retirer du groupe**. Ce retrait, confirmé d'abord,
vaut pour tout le groupe : tous vos appareils l'oublient, et il faudra l'appairer de nouveau pour
le reprendre.

Le détail du dossier indique pour chaque photo « Sauvegardée sur N appareils », en précisant
combien sont des nœuds non fiables (ils gardent une copie chiffrée, utile avec la fiche de
secours). Le résumé **Sauvegarde**, une barre et sa légende, compte les photos :

- sur au moins un appareil de confiance ;
- sur des nœuds non fiables seulement ;
- **nulle part ailleurs** : celles-là n'existent que sur ce téléphone.

Un appareil compte quand il a annoncé avoir exactement ce contenu : une copie en cours de
transfert ne compte pas encore, et une copie déjà reçue compte même si l'appareil est éteint.

## Fiche de secours

**Réglages**, **Fiche de secours** : **Créer la fiche** affiche la fiche des dossiers
gardés par un nœud non fiable (texte et QR code), à imprimer et ranger hors ligne ; les captures
d'écran sont bloquées sur cet écran. **Restaurer depuis une fiche** (aussi proposé sur l'accueil
d'un téléphone qui n'est encore relié à rien) scanne ou colle une fiche, puis restaure
chaque dossier dans un sous-dossier vide.
Voir `docs/NOEUD-NON-FIABLE.md`.

## Licences

**Réglages**, **Licences** : la licence de l'application (MIT) et celles des composants
qu'elle contient, cœur Go et bibliothèques Android, avec leurs textes.

## Ce que l'application ne fait pas

- Recevoir en direct, sans l'option « Rester connecté » : un changement fait ailleurs arrive au
  réveil suivant, pas à la seconde, sauf application ouverte (« Synchroniser maintenant »).
- Être joint quand il dort, sans cette option : le téléphone trouve les autres et s'annonce tant
  qu'il est ouvert ou qu'il synchronise, pas entre deux réveils.
- Les secrets du téléphone (clé d'appareil, clés de dossier) sont chiffrés par une clé du
  Keystore Android, propre à l'application et non exportable (`docs/CRYPTO.md` §1).
  Désinstaller l'application les efface : l'appareil devra être appairé de nouveau.
- Rien de l'application n'est sauvegardé par Android, ni copié vers un nouveau téléphone lors
  d'un transfert de données (D44) : sur un nouveau téléphone, installez l'application et
  appairez-le comme un nouvel appareil ; les dossiers reviennent des appareils avec lesquels ils
  sont partagés.
