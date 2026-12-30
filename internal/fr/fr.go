// Package fr holds the French labels of the API's machine-readable values and
// the texts shared by the command-line client, the terminal interface and the
// daemon's desktop notifications.
package fr

import (
	"fmt"
	"slices"

	"hlekkr/core/brand"
	"hlekkr/core/node"
)

// States of the device, folders and problems.
var State = map[string]string{
	"ok": "à jour", "syncing": "synchronisation en cours",
	"warning": "attention", "error": "erreur",
	"idle": "à jour", "scanning": "analyse",
}

// Problem kinds (SPEC.md §11).
var Problem = map[string]string{
	"root-missing":          "racine absente (disque non monté ?)",
	"no-file-access":        "accès aux fichiers retiré",
	"folder-error":          "dossier en erreur",
	"mass-deletion":         "suppression massive en attente de confirmation",
	"file-error":            "fichier en erreur",
	"conflict":              "conflit",
	"waiting-peer":          "en attente d'un appareil absent",
	"stale-device":          "appareil non vu depuis longtemps",
	"protocol-incompatible": "version de protocole incompatible",
	"stalled":               "synchronisation bloquée",
	"untrusted-statement":   "annonce ou révocation d'un nœud non fiable ignorée",
	"key-rotation-needed":   "clé de dossier à renouveler",
	"self-revoked":          "cet appareil a été révoqué",
	"hub-unreachable":       "pivot injoignable à son adresse publique",
	"ddns-failed":           "mise à jour du DNS dynamique en échec",
	"vault-tampered":        "données altérées par un nœud non fiable",
	"vault-block-corrupt":   "bloc chiffré abîmé sur le disque de ce nœud",
	"vault-key-retired":     "clé de dossier refusée par un nœud non fiable",
	"vault-unreadable":      "entrées d'un nœud non fiable illisibles ici",
	"no-recovery-sheet":     "fiche de secours à imprimer",
	"sheet-not-received":    "fiche de secours pas encore reçue par un nœud",
	"restore-pending":       "restauration en attente d'un nœud",
	"mobile-data-cap":       "plafond mensuel de données mobiles atteint",
	"watch-unavailable":     "surveillance des fichiers indisponible",
	"share-one-sided":       "dossier partagé d'un seul côté",
	"folder-in-clear":       "dossier resté en clair sur un nœud non fiable",
	"vault-purge-blocked":   "ancienne clé encore ouverte sur un nœud non fiable",
	"config-missing":        "configuration disparue, plus rien n'est synchronisé",
	"config-changed":        "configuration modifiée à la main, redémarrage nécessaire",
	"config-invalid":        "réglage inutilisable dans la configuration",
	"new-identity":          "nouvelle identité, appareils à appairer de nouveau",
	"state-unreadable":      "fichier d'état illisible, mis de côté",
	"save-failed":           "fichier impossible à enregistrer",
	"revocation-conflict":   "deux appareils se sont révoqués l'un l'autre",
	"revocation-kept":       "révocation maintenue après le retrait de son auteur",
	"clock-skew":            "horloge décalée",
	"trust-mismatch":        "niveau de confiance différent selon les appareils",
	"folder-key-missing":    "clé du dossier manquante",
	"problems-truncated":    "autres problèmes, non transmis",
}

// NotSent tells, next to the state of a receive-only folder, how many changes
// made in it stay there: it has all that the others have, and is not the same
// as theirs. LocalChanges says it in a sentence.
func NotSent(changes int) string {
	if changes > 1 {
		return fmt.Sprintf("%d changements non envoyés", changes)
	}
	return fmt.Sprintf("%d changement non envoyé", changes)
}

func LocalChanges(changes int) string {
	if changes > 1 {
		return fmt.Sprintf("%d changements faits ici ne sont pas envoyés (réception seule)", changes)
	}
	return fmt.Sprintf("%d changement fait ici n'est pas envoyé (réception seule)", changes)
}

// HereOnly tells why a device removed from this one stays in the group, "" if it
// leaves it. The group follows neither an untrusted node nor a device that it
// has removed, but against the one that removed it (docs/CRYPTO.md §4).
func HereOnly(st node.Status, device string) string {
	if st.Untrusted {
		return "Cet ordinateur est un nœud non fiable : un appareil se retire du groupe depuis un appareil de confiance."
	}
	// Without a device, the notice is of a group that this one left for another.
	var by []string
	for _, p := range st.Problems {
		if p.Kind == "self-revoked" && p.Source == "" && p.Device != "" {
			by = append(by, p.Device)
		}
	}
	if len(by) == 0 || slices.Contains(by, device) {
		return ""
	}
	return "Cet ordinateur ne fait plus partie du groupe : un appareil retiré d'ici y reste."
}

// NoSheet is what a recovery sheet is for (SPEC.md §14), said wherever one is
// asked for or shown.
const NoSheet = "Sans elle, si vous perdez tous vos appareils de confiance, la copie gardée par un nœud non fiable est illisible pour toujours."

// SheetUnreceived is said of a sheet that was just made when none of its nodes
// is connected (node.RecoverySheet).
const SheetUnreceived = "Aucun de ces nœuds n'est connecté : la fiche n'ouvrira rien tant que l'un d'eux n'aura pas revu cet appareil."

// GiveUpNode is what it costs to wait no more for a node of a restoration
// (the action give-up-node), said before that is done.
const GiveUpNode = "Les fichiers que lui seul garde ne reviendront pas : il faudra présenter de nouveau la fiche de secours."

// OlderDaemon is said instead of a request that an older daemon would take for
// something else (node.APIVersion).
const OlderDaemon = "Le démon en cours est plus ancien que cette commande : redémarrez-le, puis recommencez."

// RestartDaemon is said of a daemon that is not of the version of this program,
// "" for one that is: an update leaves it running.
func RestartDaemon(version string) string {
	if version == "" || version == brand.Version || brand.Version == "dev" {
		return ""
	}
	return brand.CLIName + " " + brand.Version + " : redémarrer le démon"
}

// SheetEnd is the line below a recovery sheet: none of its characters can
// belong to the sheet, whose text ends there even in a copy of the whole
// screen (vault.DecodeSheet).
const SheetEnd = "----------------------------------------"

// RestoreWarning says what is to be known of the recovery sheet that has just
// been used (node.RestoreResult).
var RestoreWarning = map[string]string{
	"sheet-corrected": "un caractère mal recopié de la fiche a été retrouvé et corrigé.",
	"sheet-unchecked": "cette fiche, faite par une version plus ancienne, n'a pas de somme de contrôle : une erreur de copie y passe inaperçue. " +
		"Si des fichiers n'arrivent pas, comparez le texte à la fiche imprimée.",
}

// Event types worth a sentence.
var Event = map[string]string{
	"device-paired":          "appareil appairé",
	"device-introduced":      "nouvel appareil ajouté au groupe",
	"device-revoked":         "appareil révoqué",
	"pairing-refused":        "appairage refusé",
	"untrusted-statement":    "déclaration d'un nœud non fiable ignorée",
	"folder-offered":         "dossier proposé",
	"folder-offer-ignored":   "dossier proposé ignoré",
	"share-one-sided":        "dossier partagé d'un seul côté",
	"conflict":               "conflit",
	"conflict-resolved":      "conflit résolu",
	"key-rotation-needed":    "clé de dossier à renouveler",
	"key-rotated":            "clé de dossier renouvelée",
	"device-rejected":        "connexion d'un appareil inconnu refusée",
	"protocol-incompatible":  "version de protocole incompatible",
	"hub-unreachable":        "pivot injoignable à son adresse publique",
	"ddns-failed":            "mise à jour du DNS dynamique en échec",
	"vault-tampered":         "altération détectée sur un nœud non fiable",
	"vault-block-corrupt":    "bloc chiffré abîmé sur le disque de ce nœud",
	"vault-block-repaired":   "blocs chiffrés abîmés reçus de nouveau",
	"vault-unreadable":       "entrées scellées avec une clé absente ici",
	"vault-entry-refused":    "entrées refusées par le coffre",
	"vault-purged":           "anciennes clés oubliées par le coffre",
	"vault-purged-key":       "entrées d'un nœud non fiable scellées avec une clé remplacée, ignorées",
	"recovery-refused":       "fiche de secours périmée refusée",
	"recovery-sheet-created": "fiche de secours créée",
	"restore-started":        "restauration commencée",
	"device-restored":        "appareil restauré depuis une fiche de secours",
	"remote-problems":        "problèmes signalés par un autre appareil",
	"events-lost":            "événements manquants",
}

// Label returns m[k], or k itself.
func Label(m map[string]string, k string) string {
	if v, ok := m[k]; ok {
		return v
	}
	return k
}

// Bytes is a size in binary units, the French way ("3.2 Gio").
func Bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d o", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cio", float64(n)/float64(div), "KMGTPE"[exp])
}
