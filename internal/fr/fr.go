// Package fr holds the French labels of the API's machine-readable values,
// shared by the command-line client and the daemon's desktop notifications.
package fr

import (
	"fmt"

	"hlekkr/core/brand"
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
	"restore-pending":       "restauration en attente d'un nœud",
	"mobile-data-cap":       "plafond mensuel de données mobiles atteint",
	"problems-truncated":    "autres problèmes, non transmis",
}

// Action is the command that resolves a problem; %[1]s is the folder,
// %[2]s the file name, %[3]s the device, %[4]s the problem kind.
var Action = map[string]string{
	"confirm-deletions": brand.CLIName + " confirm-deletions %[1]s",
	"rescan":            brand.CLIName + " rescan %[1]s",
	"rotate-key":        brand.CLIName + " rotate-key %[1]s",
	"resolve-conflict":  brand.CLIName + " resolve %[1]s '%[2]s' --keep original|conflict|both",
	"dismiss":           brand.CLIName + " dismiss %[4]s",
	"recovery-sheet":    brand.CLIName + " recovery-sheet > fiche.txt, puis imprimez-la et effacez le fichier",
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
	"vault-unreadable":       "entrées scellées avec une clé absente ici",
	"vault-entry-refused":    "entrées refusées par le coffre",
	"vault-purged":           "anciennes clés oubliées par le coffre",
	"vault-purged-key":       "entrées d'un nœud non fiable scellées avec une clé remplacée, ignorées",
	"recovery-refused":       "fiche de secours périmée refusée",
	"recovery-sheet-created": "fiche de secours créée",
	"restore-started":        "restauration commencée",
	"device-restored":        "appareil restauré depuis une fiche de secours",
	"remote-problems":        "problèmes signalés par un autre appareil",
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
