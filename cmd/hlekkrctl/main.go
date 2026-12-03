// Command hlekkrctl is the command-line client of the daemon's local API
// (SPEC.md §11). With --json it prints the API's JSON unchanged, which is
// what the desktop panel reads.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/node"
)

const usage = `Usage : %[1]s [--socket CHEMIN] [--json] COMMANDE

Commandes :
  status                          état global et problèmes
  id                              identifiant de cet appareil
  folders                         liste des dossiers
  folder ID                       détail d'un dossier
  folder add ID CHEMIN [--type T] [--label L] [--device ID]... [--ignore MOTIF]...
  folder remove ID                arrête la synchronisation (les fichiers restent)
  rescan ID                       rescanne un dossier maintenant
  confirm-deletions ID            confirme une suppression massive en attente
  devices                         liste des appareils
  device add ID [--name N] [--addr HÔTE:PORT]... [--trust trusted|untrusted]
  device remove ID
  events [--follow] [--since N]   événements (une ligne JSON par événement avec --json)
  version
`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

type cli struct {
	c    *api.Client
	json bool
	out  io.Writer
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "erreur :", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet(brand.CLIName, flag.ContinueOnError)
	socket := fs.String("socket", config.DefaultPaths().Socket, "socket de l'API locale")
	jsonOut := fs.Bool("json", false, "sortie JSON")
	fs.Usage = func() { fmt.Fprintf(fs.Output(), usage, brand.CLIName) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return errors.New("commande manquante")
	}
	c := &cli{c: api.NewClient(*socket), json: *jsonOut, out: out}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	cmd, rest := rest[0], rest[1:]
	switch cmd {
	case "status":
		return c.status(ctx)
	case "id":
		var st node.Status
		if err := c.c.Do(ctx, "GET", "/status", nil, &st); err != nil {
			return err
		}
		if c.json {
			return c.print(map[string]string{"id": st.DeviceID, "name": st.Name})
		}
		fmt.Fprintln(out, st.DeviceID)
		return nil
	case "folders":
		return c.folders(ctx)
	case "folder":
		if len(rest) == 0 {
			return errors.New("folder : identifiant manquant")
		}
		switch rest[0] {
		case "add":
			return c.folderAdd(ctx, rest[1:])
		case "remove":
			if len(rest) != 2 {
				return errors.New("folder remove ID")
			}
			return c.simple(ctx, "DELETE", "/folders/"+rest[1], "Dossier retiré ; ses fichiers sont conservés.")
		}
		return c.folder(ctx, rest[0])
	case "rescan":
		if len(rest) != 1 {
			return errors.New("rescan ID")
		}
		return c.simple(ctx, "POST", "/folders/"+rest[0]+"/rescan", "Rescan demandé.")
	case "confirm-deletions":
		if len(rest) != 1 {
			return errors.New("confirm-deletions ID")
		}
		return c.simple(ctx, "POST", "/folders/"+rest[0]+"/confirm-deletions", "Suppressions confirmées.")
	case "devices":
		return c.devices(ctx)
	case "device":
		if len(rest) == 0 {
			return errors.New("device add|remove")
		}
		switch rest[0] {
		case "add":
			return c.deviceAdd(ctx, rest[1:])
		case "remove":
			if len(rest) != 2 {
				return errors.New("device remove ID")
			}
			return c.simple(ctx, "DELETE", "/devices/"+rest[1], "Appareil retiré.")
		}
		return fmt.Errorf("device %s : commande inconnue", rest[0])
	case "events":
		return c.events(ctx, rest)
	case "version":
		fmt.Fprintln(out, brand.CLIName, brand.Version)
		return nil
	}
	fs.Usage()
	return fmt.Errorf("commande inconnue : %s", cmd)
}

func (c *cli) print(v any) error {
	enc := json.NewEncoder(c.out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (c *cli) simple(ctx context.Context, method, path, msg string) error {
	var res map[string]any
	if err := c.c.Do(ctx, method, path, nil, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	fmt.Fprintln(c.out, msg)
	return nil
}

// French labels for the API's machine-readable values.
var (
	stateLabel = map[string]string{
		node.StateOK: "à jour", node.StateSyncing: "synchronisation en cours",
		node.StateWarning: "attention", node.StateError: "erreur",
		"idle": "à jour", "scanning": "analyse",
	}
	problemLabel = map[string]string{
		"root-missing":          "racine absente (disque non monté ?)",
		"folder-error":          "dossier en erreur",
		"mass-deletion":         "suppression massive en attente de confirmation",
		"file-error":            "fichier en erreur",
		"conflict":              "conflit",
		"waiting-peer":          "en attente d'un appareil absent",
		"stale-device":          "appareil non vu depuis longtemps",
		"protocol-incompatible": "version de protocole incompatible",
		"stalled":               "synchronisation bloquée",
	}
	actionLabel = map[string]string{
		"confirm-deletions": brand.CLIName + " confirm-deletions %s",
		"rescan":            brand.CLIName + " rescan %s",
	}
)

func label(m map[string]string, k string) string {
	if v, ok := m[k]; ok {
		return v
	}
	return k
}

func (c *cli) status(ctx context.Context) error {
	var st node.Status
	if err := c.c.Do(ctx, "GET", "/status", nil, &st); err != nil {
		return err
	}
	if c.json {
		return c.print(st)
	}
	fmt.Fprintf(c.out, "État : %s\n", label(stateLabel, st.State))
	fmt.Fprintf(c.out, "Appareil : %s (%s)\n", st.Name, st.DeviceID)
	fmt.Fprintf(c.out, "Dossiers : %d, appareils connectés : %d/%d\n", st.Folders, st.Connected, st.Devices)
	if len(st.Problems) == 0 {
		return nil
	}
	fmt.Fprintf(c.out, "\nProblèmes (%d) :\n", len(st.Problems))
	for _, p := range st.Problems {
		where := p.Folder
		if p.Name != "" {
			where += "/" + p.Name
		}
		if where == "" && p.Device != "" {
			where = shortID(p.Device)
		}
		fmt.Fprintf(c.out, "  [%s] %s : %s — %s\n", label(stateLabel, p.Level), label(problemLabel, p.Kind), where, p.Message)
		if a, ok := actionLabel[p.Action]; ok {
			fmt.Fprintf(c.out, "      action : "+a+"\n", p.Folder)
		}
	}
	return nil
}

func shortID(id string) string {
	if len(id) > 7 {
		return id[:7]
	}
	return id
}

func humanBytes(n int64) string {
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

func (c *cli) folders(ctx context.Context) error {
	var fs []node.FolderStatus
	if err := c.c.Do(ctx, "GET", "/folders", nil, &fs); err != nil {
		return err
	}
	if c.json {
		return c.print(fs)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tÉTAT\tFICHIERS\tTAILLE\tÀ RECEVOIR\tCHEMIN")
	for _, f := range fs {
		state := label(stateLabel, string(f.State))
		if len(f.Errors)+len(f.Conflicts) > 0 {
			state += fmt.Sprintf(" (%d problème(s))", len(f.Errors)+len(f.Conflicts))
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%d\t%s\n", f.ID, state, f.LocalFiles, humanBytes(f.LocalBytes), f.NeedFiles+f.NeedDeletions, f.Path)
	}
	return tw.Flush()
}

func (c *cli) folder(ctx context.Context, id string) error {
	var f node.FolderStatus
	if err := c.c.Do(ctx, "GET", "/folders/"+id, nil, &f); err != nil {
		return err
	}
	if c.json {
		return c.print(f)
	}
	fmt.Fprintf(c.out, "Dossier %s (%s), type %s\n", f.ID, f.Label, f.Type)
	fmt.Fprintf(c.out, "Chemin : %s\n", f.Path)
	fmt.Fprintf(c.out, "État : %s", label(stateLabel, string(f.State)))
	if f.Error != "" {
		fmt.Fprintf(c.out, " — %s", f.Error)
	}
	fmt.Fprintln(c.out)
	fmt.Fprintf(c.out, "Local : %d fichiers, %d dossiers, %s\n", f.LocalFiles, f.LocalDirectories, humanBytes(f.LocalBytes))
	fmt.Fprintf(c.out, "À recevoir : %d fichiers (%s), %d suppressions\n", f.NeedFiles, humanBytes(f.NeedBytes), f.NeedDeletions)
	if f.PendingDeletions > 0 {
		fmt.Fprintf(c.out, "Suppression massive en attente : %d fichiers — %s confirm-deletions %s\n", f.PendingDeletions, brand.CLIName, f.ID)
	}
	if !f.LastScan.IsZero() {
		fmt.Fprintf(c.out, "Dernier scan : %s\n", f.LastScan.Local().Format(time.DateTime))
	}
	if len(f.Waiting) > 0 {
		ids := make([]string, 0, len(f.Waiting))
		for id := range f.Waiting {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Fprintf(c.out, "En attente de %s : %d éléments\n", shortID(id), f.Waiting[id])
		}
	}
	for _, e := range f.Errors {
		fmt.Fprintf(c.out, "Erreur : %s — %s\n", e.Name, e.Message)
	}
	for _, cf := range f.Conflicts {
		fmt.Fprintf(c.out, "Conflit : %s\n", cf)
	}
	return nil
}

func (c *cli) folderAdd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("folder add", flag.ContinueOnError)
	typ := fs.String("type", "sendreceive", "sendreceive, sendonly ou receiveonly")
	lbl := fs.String("label", "", "libellé")
	var devices, ignore multi
	fs.Var(&devices, "device", "appareil avec qui partager (répétable)")
	fs.Var(&ignore, "ignore", "motif à exclure (répétable)")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("folder add ID CHEMIN")
	}
	path, err := config.ExpandPath(absPath(pos[1]))
	if err != nil {
		return err
	}
	req := api.FolderRequest{ID: pos[0], Label: *lbl, Path: path, Type: *typ, Devices: devices, Ignore: ignore}
	var res map[string]any
	if err := c.c.Do(ctx, "POST", "/folders", req, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	fmt.Fprintf(c.out, "Dossier %s ajouté (%s).\n", req.ID, path)
	return nil
}

func (c *cli) devices(ctx context.Context) error {
	var ds []node.DeviceStatus
	if err := c.c.Do(ctx, "GET", "/devices", nil, &ds); err != nil {
		return err
	}
	if c.json {
		return c.print(ds)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNOM\tCONFIANCE\tÉTAT\tDERNIER CONTACT")
	for _, d := range ds {
		state := "déconnecté"
		if d.Connected {
			state = "connecté (" + d.Address + ")"
		}
		if d.Problem != "" {
			state += " — " + d.Problem
		}
		seen := "jamais"
		if !d.LastSeen.IsZero() {
			seen = d.LastSeen.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", shortID(d.ID), d.Name, d.Trust, state, seen)
	}
	return tw.Flush()
}

func (c *cli) deviceAdd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("device add", flag.ContinueOnError)
	name := fs.String("name", "", "nom")
	trust := fs.String("trust", "trusted", "trusted ou untrusted")
	var addrs multi
	fs.Var(&addrs, "addr", "adresse hôte:port (répétable)")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("device add ID")
	}
	req := api.DeviceRequest{ID: pos[0], Name: *name, Addresses: addrs, Trust: *trust}
	var res map[string]any
	if err := c.c.Do(ctx, "POST", "/devices", req, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	fmt.Fprintln(c.out, "Appareil ajouté.")
	return nil
}

func (c *cli) events(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	follow := fs.Bool("follow", false, "attendre les nouveaux événements")
	since := fs.Int64("since", 0, "à partir de cet identifiant")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return c.c.Events(ctx, *since, *follow, func(raw []byte, e node.Event) bool {
		if c.json {
			fmt.Fprintf(c.out, "%s\n", raw)
			return true
		}
		where := e.Folder
		if e.Name != "" {
			where += "/" + e.Name
		}
		if e.Device != "" {
			where = strings.TrimPrefix(where+" "+shortID(e.Device), " ")
		}
		fmt.Fprintf(c.out, "%d %s %-22s %s %s\n", e.ID, e.Time.Local().Format(time.TimeOnly), e.Type, where, e.Message)
		return true
	})
}

// parseInterleaved accepts flags before, between and after positional
// arguments.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func absPath(p string) string {
	if strings.HasPrefix(p, "~") || strings.HasPrefix(p, "/") {
		return p
	}
	wd, err := os.Getwd()
	if err != nil {
		return p
	}
	return wd + "/" + p
}
