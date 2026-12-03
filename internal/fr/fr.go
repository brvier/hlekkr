// Package fr holds the French labels of the API's machine-readable values,
// shared by the command-line client and the daemon's desktop notifications.
package fr

import "hlekkr/core/brand"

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
}

// Action is the command that resolves a problem; %[1]s is the folder,
// %[2]s the file name, %[3]s the device, %[4]s the problem kind.
var Action = map[string]string{
	"confirm-deletions": brand.CLIName + " confirm-deletions %[1]s",
	"rescan":            brand.CLIName + " rescan %[1]s",
	"rotate-key":        brand.CLIName + " rotate-key %[1]s",
	"resolve-conflict":  brand.CLIName + " resolve %[1]s '%[2]s' --keep original|conflict|both",
	"dismiss":           brand.CLIName + " dismiss %[4]s",
}

// Event types worth a sentence.
var Event = map[string]string{
	"device-paired":         "appareil appairé",
	"device-introduced":     "nouvel appareil ajouté au groupe",
	"device-revoked":        "appareil révoqué",
	"pairing-refused":       "appairage refusé",
	"untrusted-statement":   "déclaration d'un nœud non fiable ignorée",
	"folder-offered":        "dossier proposé",
	"conflict":              "conflit",
	"conflict-resolved":     "conflit résolu",
	"key-rotation-needed":   "clé de dossier à renouveler",
	"key-rotated":           "clé de dossier renouvelée",
	"device-rejected":       "connexion d'un appareil inconnu refusée",
	"protocol-incompatible": "version de protocole incompatible",
	"hub-unreachable":       "pivot injoignable à son adresse publique",
	"ddns-failed":           "mise à jour du DNS dynamique en échec",
}

// Label returns m[k], or k itself.
func Label(m map[string]string, k string) string {
	if v, ok := m[k]; ok {
		return v
	}
	return k
}
