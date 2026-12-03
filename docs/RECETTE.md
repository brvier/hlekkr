# Recette

Résultats des critères d'acceptation de `SPEC.md` §12, phase par phase : ce qui a été vérifié,
comment, et ce qui ne l'a pas été.

## Phase 1 — cœur, deux machines Linux, réseau local (2026-12-03)

Machine : Linux x86_64, 12 cœurs, Go 1.27.4. Les deux démons tournent sur la même machine et se
parlent par la boucle locale ; aucun test entre deux machines physiques.

| Critère | Vérification | Résultat |
|---|---|---|
| Synchronisation dans les deux sens : création, modification, renommage, suppression, sous-dossiers | `test/e2e` `TestBasicOperations` (binaires réels, `hlekkrctl`), `core/node` `TestTwoNodesSyncBothWays` | OK ; le fichier supprimé est retrouvé dans la corbeille de l'autre côté |
| Fichier de 2 Gio | `make e2e-big` (`TestKill9DuringTransferResumes`) | OK |
| 10 000 petits fichiers | `TestManySmallFiles` | OK : 21 s machine au repos, 44 s à 1 min 47 s sous charge ou avec le détecteur de concurrence |
| Arrêt brutal (`kill -9`) du récepteur en plein transfert | `TestKill9DuringTransferResumes` : arrêt à 513 Mio sur 2 048 Mio | OK : reprise, fichier identique (SHA-256), aucun fichier temporaire restant |
| Coupure réseau en plein transfert | `TestNetworkCutDuringTransferResumes` : proxy TCP coupé à 257 Mio sur 1 024 Mio, rétabli 3 s plus tard | OK : reconnexion automatique, fichier identique |
| Modification concurrente : les deux versions des deux côtés | `TestConcurrentModification`, `core/node` `TestConcurrentEditKeepsBothVersions` | OK ; conflit signalé dans l'état des deux appareils |
| Refus : pas d'hybride | `core/transport` `TestClassicalOnlyRefused` (client et serveur), `TestRefusals` (démon réel) | OK |
| Refus : `DeviceID` inconnu | `TestUnknownDeviceRejectedBeforeAnyMessage` : le serveur n'envoie rien après le rejet (moins de 100 octets, l'alerte TLS) ; `TestRefusals` : événement `device-rejected` | OK |
| Banc `sim/` : 3 nœuds, opérations aléatoires, partitions, arrêts, 1 000 graines | `make sim SEEDS=1000` | OK ; également 3 000 scénarios à 4 nœuds et 400 étapes |
| Fuzzing du décodage et de l'authentification | `make fuzz` : `FuzzReadMessage`, `FuzzVerifyAuth`, `FuzzServerFirstMessage` | OK (passes courtes de 10 à 15 s par cible) |

Défauts trouvés et corrigés pendant la recette :

- deux appareils pouvaient diverger sans erreur quand des résolutions de conflit aboutissaient au
  même vecteur de versions pour deux contenus différents (simulation, graine 100886 ; D8) ;
- un dossier ajouté après l'ouverture de la session n'envoyait jamais son index au pair
  (`core/model` `TestFolderAddedAfterConnection`) ;
- la copie de conflit créée localement n'entrait dans l'index qu'au scan suivant.

Point ouvert : lors d'un passage de `TestManySmallFiles` sur une machine très chargée (vérifications,
simulation et fuzzing en parallèle), le récepteur est resté bloqué avec environ 2 700 fichiers à
recevoir pendant 10 minutes. Cause non trouvée ; non reproduit en neuf passages, dont trois dans les
mêmes conditions de charge. En conséquence : l'état signale désormais `stalled` (synchronisation
bloquée) quand un dossier a des éléments à recevoir d'un appareil connecté sans aucun progrès
depuis 10 minutes, et le test de recette relève la pile de toutes les goroutines des démons en cas
d'échec.

Non vérifié en phase 1 : deux machines physiques distinctes sur un vrai réseau local.
