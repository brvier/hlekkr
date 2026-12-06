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
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/node"
	"hlekkr/core/pairing"
	"hlekkr/internal/fr"
	"hlekkr/internal/tui"
)

const usage = `Usage : %[1]s [--socket CHEMIN] [--json] COMMANDE

Commandes :
  ui                              interface plein écran dans le terminal (aussi par SSH)
  status                          état global et problèmes
  overview                        état, dossiers et appareils en un seul JSON (panneau)
  id                              identifiant de cet appareil
  folders                         liste des dossiers
  folder ID                       détail d'un dossier
  folder add ID CHEMIN [--type T] [--label L] [--device ID]... [--ignore MOTIF]...
  folder remove ID                arrête la synchronisation (les fichiers restent)
  folder pause|resume ID          suspend ou reprend un dossier
  folder ignore ID                ne propose plus ce dossier d'un autre appareil
                                  (folder add l'accepte encore)
  folder share|unshare ID APPAREIL
  rescan ID                       rescanne un dossier maintenant
  confirm-deletions ID            confirme une suppression massive en attente
  conflicts ID                    copies de conflit d'un dossier, avec les deux versions
  resolve ID NOM --keep original|conflict|both
                                  résout un conflit (NOM : la copie en conflit)
  rotate-key ID                   renouvelle la clé d'un dossier
  recovery-sheet                  fiche de secours des dossiers gardés par un nœud non fiable
  restore FICHIER|- DOSSIER       restaure depuis une fiche de secours (un sous-dossier vide par dossier)
  devices                         liste des appareils
  device add ID [--name N] [--addr HÔTE:PORT]... [--trust trusted|untrusted]
  device remove APPAREIL          révoque un appareil (transmis à tout le groupe)

Appairage :
  pair [--trust trusted|untrusted] [--folder ID]...
                                  affiche un QR code à scanner par le nouvel appareil
  pair CHAÎNE                     rejoint le groupe de l'appareil qui a affiché CHAÎNE
  join                            appareil sans écran : affiche une chaîne à adopter
  adopt CHAÎNE [--trust trusted|untrusted] [--folder ID]...
                                  adopte l'appareil qui a affiché CHAÎNE (join)
  pair cancel                     annule les jetons en cours

  dismiss TYPE [--folder ID] [--device APPAREIL] [--source APPAREIL]
                                  efface un avertissement déjà lu (--source : celui
                                  d'un autre appareil, qui l'efface chez lui)
  events [--follow] [--since N]   événements (une ligne JSON par événement avec --json)
  version

APPAREIL : identifiant complet, début d'identifiant ou nom.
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
	case "ui":
		if c.json || len(rest) > 0 {
			return errors.New("ui : ni argument ni --json")
		}
		return tui.Run(c.c, os.Stdin, os.Stdout)
	case "status":
		return c.status(ctx)
	case "overview":
		return c.overview(ctx)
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
		case "ignore":
			if len(rest) != 2 {
				return errors.New("folder ignore ID")
			}
			return c.simple(ctx, "POST", "/offered/"+rest[1]+"/ignore",
				"Dossier ignoré ; « "+brand.CLIName+" folder add "+rest[1]+" CHEMIN » l'accepte encore.")
		case "pause", "resume":
			if len(rest) != 2 {
				return errors.New("folder pause|resume ID")
			}
			msg := map[string]string{"pause": "Dossier suspendu.", "resume": "Dossier repris."}[rest[0]]
			return c.simple(ctx, "POST", "/folders/"+rest[1]+"/"+rest[0], msg)
		case "share", "unshare":
			if len(rest) != 3 {
				return errors.New("folder share|unshare ID APPAREIL")
			}
			dev, err := c.resolveDevice(ctx, rest[2])
			if err != nil {
				return err
			}
			if rest[0] == "share" {
				return c.call(ctx, "POST", "/folders/"+rest[1]+"/devices", api.ShareRequest{Device: dev}, "Dossier partagé.")
			}
			return c.simple(ctx, "DELETE", "/folders/"+rest[1]+"/devices/"+dev, "Partage retiré.")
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
	case "conflicts":
		if len(rest) != 1 {
			return errors.New("conflicts ID")
		}
		return c.conflicts(ctx, rest[0])
	case "resolve":
		return c.resolve(ctx, rest)
	case "rotate-key":
		if len(rest) != 1 {
			return errors.New("rotate-key ID")
		}
		var res map[string]uint32
		if err := c.c.Do(ctx, "POST", "/folders/"+rest[0]+"/rotate-key", nil, &res); err != nil {
			return err
		}
		if c.json {
			return c.print(res)
		}
		fmt.Fprintf(c.out, "Nouvelle clé du dossier %s : génération %d.\n", rest[0], res["generation"])
		return nil
	case "recovery-sheet":
		return c.recoverySheet(ctx)
	case "restore":
		return c.restore(ctx, rest)
	case "pair":
		if len(rest) == 1 && rest[0] == "cancel" {
			return c.simple(ctx, "DELETE", "/pairing", "Jetons d'appairage annulés.")
		}
		return c.pair(ctx, rest, false)
	case "adopt":
		return c.pair(ctx, rest, true)
	case "join":
		return c.showPairing(ctx, api.PairingRequest{Kind: "join"})
	case "dismiss":
		return c.dismiss(ctx, rest)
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
				return errors.New("device remove APPAREIL")
			}
			dev, err := c.resolveDevice(ctx, rest[1])
			if err != nil {
				return err
			}
			return c.simple(ctx, "DELETE", "/devices/"+dev, "Appareil révoqué ; la révocation est transmise aux autres appareils.")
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
	return c.call(ctx, method, path, nil, msg)
}

func (c *cli) call(ctx context.Context, method, path string, body any, msg string) error {
	var res map[string]any
	if err := c.c.Do(ctx, method, path, body, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	fmt.Fprintln(c.out, msg)
	return nil
}

var (
	stateLabel   = fr.State
	problemLabel = fr.Problem
	label        = fr.Label
)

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
	c.printHub(st)
	for _, o := range st.Offered {
		fmt.Fprintf(c.out, "Dossier proposé par %s : %s (%s) ; %s folder add %s CHEMIN, ou folder ignore %s\n",
			shortID(o.Device), o.ID, o.Label, brand.CLIName, o.ID, o.ID)
	}
	if len(st.Ignored) > 0 {
		var names []string
		for _, o := range st.Ignored {
			names = append(names, o.ID+" ("+o.Label+")")
		}
		fmt.Fprintf(c.out, "Dossiers proposés ignorés : %s (%s folder add ID CHEMIN en accepte un)\n",
			strings.Join(names, ", "), brand.CLIName)
	}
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
		source := ""
		if p.Source != "" {
			source = "(" + p.SourceName + ") "
		}
		if where != "" {
			where = " : " + where
		}
		fmt.Fprintf(c.out, "  [%s] %s%s%s — %s\n", label(stateLabel, p.Level), source, label(problemLabel, p.Kind), where, p.Message)
		if p.Source != "" {
			fmt.Fprintf(c.out, "      signalé par %s (%s) le %s\n", p.SourceName, shortID(p.Source), p.Reported.Local().Format(time.DateTime))
		}
		if a, ok := fr.Action[p.Action]; ok {
			if strings.Contains(a, "%") {
				a = fmt.Sprintf(a, p.Folder, p.Name, shortID(p.Device), p.Kind)
			}
			if p.Source != "" {
				a += " --source " + shortID(p.Source)
			}
			fmt.Fprintf(c.out, "      action : %s\n", a)
		}
	}
	return nil
}

// printHub shows the public reachability of a hub and the dynamic DNS.
func (c *cli) printHub(st node.Status) {
	at := func(t time.Time) string {
		if t.IsZero() {
			return "jamais"
		}
		return t.Local().Format(time.DateTime)
	}
	if h := st.Hub; h != nil {
		if h.Hub {
			pub := h.PublicAddress
			if pub == "" {
				pub = "aucune (public_address non configurée)"
			}
			fmt.Fprintf(c.out, "Pivot : adresse publique %s\n", pub)
			switch {
			case h.PublicAddress == "":
			case h.SelfTest.IsZero():
				fmt.Fprintln(c.out, "  auto-test : pas encore fait")
			case h.SelfTestError == "":
				fmt.Fprintf(c.out, "  auto-test : réussi (%s)\n", at(h.SelfTest))
			default:
				fmt.Fprintf(c.out, "  auto-test : échec (%s) : %s ; dernier succès : %s\n", at(h.SelfTest), h.SelfTestError, at(h.SelfTestOK))
			}
			fmt.Fprintf(c.out, "  dernière connexion depuis l'extérieur : %s\n", at(h.LastExternal))
		}
		switch {
		case h.DDNS.IsZero():
		case h.DDNSError == "":
			fmt.Fprintf(c.out, "DNS dynamique : mis à jour (%s)\n", at(h.DDNS))
		default:
			fmt.Fprintf(c.out, "DNS dynamique : échec (%s) : %s ; dernier succès : %s\n", at(h.DDNS), h.DDNSError, at(h.DDNSOK))
		}
	}
	if st.RefusedConnections > 0 {
		fmt.Fprintf(c.out, "Connexions refusées avant la poignée de main (limite par adresse) : %d\n", st.RefusedConnections)
	}
}

func shortID(id string) string {
	if len(id) > 7 {
		return id[:7]
	}
	return id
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
		fmt.Fprintf(tw, "%s\t%s\t%d\t%s\t%d\t%s\n", f.ID, state, f.LocalFiles, fr.Bytes(f.LocalBytes), f.NeedFiles+f.NeedDeletions, f.Path)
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
	fmt.Fprintf(c.out, "Dossier %s (%s), type %s", f.ID, f.Label, f.Type)
	if f.Paused {
		fmt.Fprint(c.out, ", suspendu")
	}
	fmt.Fprintln(c.out)
	fmt.Fprintf(c.out, "Chemin : %s\n", f.Path)
	devs := make([]string, len(f.Devices))
	for i, d := range f.Devices {
		devs[i] = shortID(d)
	}
	fmt.Fprintf(c.out, "Partagé avec : %s\n", strings.Join(devs, ", "))
	switch {
	case f.Vault != nil:
		v := f.Vault
		fmt.Fprintf(c.out, "Coffre chiffré : %d entrées (%d suppressions), %d blocs, %s ; aucune clé ici\n",
			v.Entries, v.Deleted, v.Blocks, fr.Bytes(v.Bytes))
	case f.KeyGeneration > 0:
		fmt.Fprintf(c.out, "Clé de dossier : génération %d\n", f.KeyGeneration)
	default:
		fmt.Fprintln(c.out, "Clé de dossier : en attente d'un appareil de confiance")
	}
	for _, vp := range f.Nodes {
		fmt.Fprintf(c.out, "Gardé par le nœud non fiable %s", shortID(vp.Device.String()))
		if vp.Tampered > 0 {
			fmt.Fprintf(c.out, " — %d altération(s) détectée(s), dernière : %s", vp.Tampered, vp.LastTamper)
		}
		if vp.Unreadable > 0 {
			fmt.Fprintf(c.out, " — %d entrée(s) scellée(s) avec une clé absente ici", vp.Unreadable)
		}
		if vp.KeyRetired {
			fmt.Fprint(c.out, " — refuse la clé courante de cet appareil")
		}
		fmt.Fprintln(c.out)
	}
	fmt.Fprintf(c.out, "État : %s", label(stateLabel, string(f.State)))
	if f.Error != "" {
		fmt.Fprintf(c.out, " — %s", f.Error)
	}
	fmt.Fprintln(c.out)
	fmt.Fprintf(c.out, "Local : %d fichiers, %d dossiers, %s\n", f.LocalFiles, f.LocalDirectories, fr.Bytes(f.LocalBytes))
	fmt.Fprintf(c.out, "À recevoir : %d fichiers (%s), %d suppressions\n", f.NeedFiles, fr.Bytes(f.NeedBytes), f.NeedDeletions)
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
	for i, d := range devices {
		if devices[i], err = c.resolveDevice(ctx, d); err != nil {
			return err
		}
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
	fmt.Fprintln(tw, "ID\tNOM\tCONFIANCE\tÉTAT\tDERNIER CONTACT\tINTRODUIT PAR")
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
		by := "-"
		if d.IntroducedBy != "" {
			by = shortID(d.IntroducedBy)
		}
		trust := map[string]string{"trusted": "de confiance", "untrusted": "non fiable"}[d.Trust]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", shortID(d.ID), d.Name, trust, state, seen, by)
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

// resolveDevice accepts a full ID, the beginning of an ID or a device name.
func (c *cli) resolveDevice(ctx context.Context, s string) (string, error) {
	if _, err := identity.ParseDeviceID(s); err == nil {
		return s, nil
	}
	var ds []node.DeviceStatus
	if err := c.c.Do(ctx, "GET", "/devices", nil, &ds); err != nil {
		return "", err
	}
	var match []string
	up := strings.ToUpper(strings.ReplaceAll(s, "-", ""))
	for _, d := range ds {
		if strings.EqualFold(d.Name, s) || (len(up) >= 4 && strings.HasPrefix(strings.ReplaceAll(d.ID, "-", ""), up)) {
			match = append(match, d.ID)
		}
	}
	switch len(match) {
	case 0:
		return "", fmt.Errorf("aucun appareil ne correspond à %q", s)
	case 1:
		return match[0], nil
	}
	return "", fmt.Errorf("%q désigne plusieurs appareils", s)
}

func (c *cli) conflicts(ctx context.Context, folder string) error {
	var list []node.Conflict
	if err := c.c.Do(ctx, "GET", "/folders/"+folder+"/conflicts", nil, &list); err != nil {
		return err
	}
	if c.json {
		return c.print(list)
	}
	if len(list) == 0 {
		fmt.Fprintln(c.out, "Aucun conflit.")
		return nil
	}
	when := func(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") }
	for _, k := range list {
		fmt.Fprintf(c.out, "%s\n", k.Original)
		if k.OriginalExists {
			fmt.Fprintf(c.out, "  fichier : %s, %s, par %s\n", fr.Bytes(k.OriginalSize), when(k.OriginalModified), k.OriginalBy)
		} else {
			fmt.Fprintln(c.out, "  fichier : supprimé depuis")
		}
		fmt.Fprintf(c.out, "  copie   : %s, %s, par %s\n", fr.Bytes(k.Size), when(k.Modified), k.By)
		fmt.Fprintf(c.out, "  %s resolve %s '%s' --keep original|conflict|both\n", brand.CLIName, folder, k.Name)
	}
	return nil
}

func (c *cli) resolve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("resolve", flag.ContinueOnError)
	keep := fs.String("keep", "", "original, conflict ou both")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 || *keep == "" {
		return errors.New("resolve ID NOM --keep original|conflict|both")
	}
	var res map[string]string
	if err := c.c.Do(ctx, "POST", "/conflicts/resolve", api.ResolveRequest{Folder: pos[0], Name: pos[1], Keep: *keep}, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	fmt.Fprintf(c.out, "Conflit résolu : %s conservé ; ce qui est écarté est dans la corbeille.\n", res["kept"])
	return nil
}

func (c *cli) dismiss(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("dismiss", flag.ContinueOnError)
	folder := fs.String("folder", "", "dossier")
	device := fs.String("device", "", "appareil concerné")
	source := fs.String("source", "", "appareil qui signale l'avertissement")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("dismiss TYPE")
	}
	dev, src := *device, *source
	if dev != "" {
		if dev, err = c.resolveDevice(ctx, dev); err != nil {
			return err
		}
	}
	if src != "" {
		if src, err = c.resolveDevice(ctx, src); err != nil {
			return err
		}
	}
	var res map[string]int
	if err := c.c.Do(ctx, "POST", "/problems/dismiss", api.DismissRequest{Kind: pos[0], Folder: *folder, Device: dev, Source: src}, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	fmt.Fprintf(c.out, "%d avertissement(s) effacé(s).\n", res["removed"])
	return nil
}

// pair creates a token (no argument) or redeems a payload.
func (c *cli) pair(ctx context.Context, args []string, adopt bool) error {
	name := "pair"
	if adopt {
		name = "adopt"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	trust := fs.String("trust", "trusted", "confiance accordée au nouvel appareil : trusted ou untrusted")
	var folders multi
	fs.Var(&folders, "folder", "dossier à partager avec le nouvel appareil (répétable)")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		if adopt {
			return errors.New("adopt CHAÎNE")
		}
		return c.showPairing(ctx, api.PairingRequest{Kind: "pair", Trust: *trust, Folders: folders})
	}
	if len(pos) != 1 {
		return fmt.Errorf("%s CHAÎNE", name)
	}
	path := "/pairing/use"
	if adopt {
		path = "/pairing/adopt"
	}
	var res node.PairResult
	if err := c.c.Do(ctx, "POST", path, api.PairingUseRequest{Payload: pos[0], Trust: *trust, Folders: folders}, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	trustFR := map[string]string{"trusted": "de confiance", "untrusted": "non fiable"}
	switch {
	case res.Already:
		fmt.Fprintf(c.out, "%s (%s) est déjà appairé.\n", res.Name, shortID(res.Device))
	case res.SelfTrust != "":
		fmt.Fprintf(c.out, "Appairé avec %s (%s). Cet appareil est %s pour le groupe.\n", res.Name, shortID(res.Device), trustFR[res.SelfTrust])
	default:
		fmt.Fprintf(c.out, "%s (%s) adopté, %s.\n", res.Name, shortID(res.Device), trustFR[res.Trust])
	}
	return nil
}

func (c *cli) showPairing(ctx context.Context, req api.PairingRequest) error {
	var offer node.PairingOffer
	if err := c.c.Do(ctx, "POST", "/pairing", req, &offer); err != nil {
		return err
	}
	if c.json {
		return c.print(offer)
	}
	fmt.Fprint(c.out, offer.QR.Terminal())
	fmt.Fprintf(c.out, "\n%s\n\n", offer.Payload)
	until := offer.Expires.Local().Format(time.TimeOnly)
	if offer.Kind == pairing.KindJoin {
		fmt.Fprintf(c.out, "Sur un appareil déjà dans le groupe : %s adopt '<chaîne ci-dessus>' (valable jusqu'à %s).\n", brand.CLIName, until)
	} else {
		fmt.Fprintf(c.out, "Sur le nouvel appareil : scanner le code, ou %s pair '<chaîne ci-dessus>' (valable jusqu'à %s, usage unique).\n", brand.CLIName, until)
	}
	return nil
}

// Overview is what the desktop panel reads in one call.
type Overview struct {
	Status  node.Status         `json:"status"`
	Folders []node.FolderStatus `json:"folders"`
	Devices []node.DeviceStatus `json:"devices"`
}

func (c *cli) overview(ctx context.Context) error {
	var o Overview
	if err := c.c.Do(ctx, "GET", "/status", nil, &o.Status); err != nil {
		return err
	}
	if err := c.c.Do(ctx, "GET", "/folders", nil, &o.Folders); err != nil {
		return err
	}
	if err := c.c.Do(ctx, "GET", "/devices", nil, &o.Devices); err != nil {
		return err
	}
	if o.Folders == nil {
		o.Folders = []node.FolderStatus{}
	}
	if o.Devices == nil {
		o.Devices = []node.DeviceStatus{}
	}
	return c.print(o)
}

// sheetText lays the sheet out for printing and retyping: groups of six
// characters, eight groups per line (spaces and case do not matter when
// typed back).
func sheetText(text string) string {
	prefix, body, _ := strings.Cut(text, ":")
	var b strings.Builder
	b.WriteString(prefix + ":\n")
	for i := 0; i < len(body); i += 6 {
		b.WriteString(body[i:min(i+6, len(body))])
		switch {
		case i+6 >= len(body):
			b.WriteString("\n")
		case (i/6)%8 == 7:
			b.WriteString("\n")
		default:
			b.WriteString(" ")
		}
	}
	return b.String()
}

func (c *cli) recoverySheet(ctx context.Context) error {
	var sh node.RecoverySheet
	if err := c.c.Do(ctx, "POST", "/recovery-sheet", nil, &sh); err != nil {
		return err
	}
	if c.json {
		return c.print(sh)
	}
	fmt.Fprintf(c.out, "Fiche de secours — créée le %s\n", sh.Created.Local().Format("2006-01-02 15:04"))
	fmt.Fprintf(c.out, "Dossiers : %s\n", strings.Join(sh.Folders, ", "))
	fmt.Fprintf(c.out, "Nœuds non fiables : %s\n\n", strings.Join(sh.Nodes, ", "))
	fmt.Fprintln(c.out, "Imprimez cette fiche et rangez-la hors ligne. Avec elle et un de ces nœuds, un nouvel")
	fmt.Fprintln(c.out, "appareil restaure ces dossiers : "+brand.CLIName+" restore FICHIER DOSSIER.")
	fmt.Fprintln(c.out, "Qui la lit peut lire ces dossiers. Elle ne couvre pas les clés renouvelées après sa création.")
	fmt.Fprintln(c.out)
	fmt.Fprint(c.out, sheetText(sh.Text))
	if sh.QR != nil {
		fmt.Fprintln(c.out)
		fmt.Fprint(c.out, sh.QR.Terminal())
	}
	return nil
}

func (c *cli) restore(ctx context.Context, args []string) error {
	if len(args) != 2 {
		return errors.New("restore FICHIER|- DOSSIER")
	}
	var b []byte
	var err error
	if args[0] == "-" {
		b, err = io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	} else {
		b, err = os.ReadFile(args[0])
	}
	if err != nil {
		return err
	}
	dir := args[1]
	if !strings.HasPrefix(dir, "~") {
		if dir, err = filepath.Abs(dir); err != nil {
			return err
		}
	}
	if dir, err = config.ExpandPath(dir); err != nil {
		return err
	}
	var res node.RestoreResult
	if err := c.c.Do(ctx, "POST", "/restore", api.RestoreRequest{Sheet: string(b), Dir: dir}, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	ids := make([]string, 0, len(res.Folders))
	for id := range res.Folders {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	fmt.Fprintln(c.out, "Restauration commencée ; les fichiers arrivent à mesure que les nœuds les envoient :")
	for _, id := range ids {
		fmt.Fprintf(c.out, "  %s -> %s\n", id, res.Folders[id])
	}
	fmt.Fprintf(c.out, "Suivi : %s status\n", brand.CLIName)
	return nil
}
