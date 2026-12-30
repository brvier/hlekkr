// Command hlekkrctl is the command-line client of the daemon's local API
// (SPEC.md §11). With --json it prints the API's JSON unchanged, which is
// what the desktop panel reads.
package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/node"
	"hlekkr/core/pairing"
	"hlekkr/core/vault"
	"hlekkr/internal/fr"
	"hlekkr/internal/safe"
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
  folder add ID                   sur un nœud non fiable, garde un dossier proposé ou retiré
  folder remove ID                arrête la synchronisation (les fichiers restent)
  folder pause|resume ID          suspend ou reprend un dossier
  folder ignore ID                ne propose plus ce dossier d'un autre appareil
                                  (folder add l'accepte encore)
  folder share|unshare ID APPAREIL
  rescan ID                       rescanne un dossier maintenant
  confirm-deletions ID [--count N]
                                  confirme une suppression massive en attente (N : le
                                  nombre affiché ; refusé s'il en attend davantage)
  conflicts ID                    copies de conflit d'un dossier, avec les deux versions
  resolve ID --keep original|conflict|both -- NOM
                                  résout un conflit (NOM : la copie en conflit)
  rotate-key ID                   renouvelle la clé d'un dossier
  recovery-sheet [--output FICHIER]
                                  fiche de secours des dossiers gardés par un nœud non fiable,
                                  affichée, ou écrite dans un nouveau fichier à imprimer
  restore FICHIER|- DOSSIER       restaure depuis une fiche de secours (un sous-dossier vide par dossier)
  devices                         liste des appareils
  device add ID [--name N] [--addr HÔTE:PORT]... [--trust trusted|untrusted]
                                  déclare un appareil, ou change son nom ou ses adresses
  device remove APPAREIL          révoque un appareil (transmis à tout le groupe)

Appairage :
  pair [--trust trusted|untrusted] [--folder ID]...
                                  affiche un QR code à scanner par le nouvel appareil
  pair CHAÎNE|-                   rejoint le groupe de l'appareil qui a affiché CHAÎNE
  join                            appareil sans écran : affiche une chaîne à adopter
  adopt [CHAÎNE|-] [--trust trusted|untrusted] [--folder ID]...
                                  adopte l'appareil qui a affiché CHAÎNE (join) ; sans
                                  elle, la demande
  pair cancel                     annule les jetons en cours

  dismiss TYPE [--folder ID] [--device APPAREIL] [--source APPAREIL]
                                  efface un avertissement déjà lu (--source : celui
                                  d'un autre appareil, qui l'efface chez lui)
  events [--follow] [--since N]   événements (une ligne JSON par événement avec --json)
  version

APPAREIL : identifiant complet, début d'identifiant ou nom.
« - » : lu sur l'entrée standard. Les autres comptes de la machine peuvent lire les
arguments d'une commande, et CHAÎNE fait entrer dans le groupe le premier qui l'emploie.
Après « -- », tout est argument, même ce qui commence par un tiret.
`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

type cli struct {
	c    *api.Client
	json bool
	in   io.Reader
	out  *output
	// notes are for the person at the keyboard, not for the file that out may
	// be redirected to.
	notes io.Writer
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		// On one line, even several errors at once.
		printf(os.Stderr, "erreur : %s\n", strings.ReplaceAll(err.Error(), "\n", " ; "))
		os.Exit(1)
	}
}

func run(args []string, in io.Reader, out, notes io.Writer) error {
	fs := flag.NewFlagSet(brand.CLIName, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socket := fs.String("socket", config.DefaultPaths().Socket, "")
	c := &cli{in: in, out: &output{w: out}, notes: notes}
	fs.BoolVar(&c.json, "json", false, "")
	err := fs.Parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
	case err != nil:
		err = fmt.Errorf("option refusée, %w (« %s -h » les liste)", err, brand.CLIName)
	case fs.NArg() == 0:
		fmt.Fprintf(notes, usage, brand.CLIName)
		err = errors.New("commande manquante")
	default:
		c.c = api.NewClient(*socket)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		err = c.command(ctx, fs.Arg(0), fs.Args()[1:])
	}
	if errors.Is(err, flag.ErrHelp) {
		// Asked for, after a command too: which then does nothing.
		fmt.Fprintf(c.out, usage, brand.CLIName)
		err = nil
	}
	if err == nil && c.out.err != nil {
		err = fmt.Errorf("la sortie n'a pas été écrite en entier : %w", c.out.err)
	}
	return err
}

func (c *cli) command(ctx context.Context, cmd string, args []string) error {
	// A command without arguments, and one on a folder that it names.
	alone := func(do func(context.Context) error) error {
		if _, err := parse(c.flags(cmd), 0, 0, args); err != nil {
			return err
		}
		return do(ctx)
	}
	onFolder := func(do func(context.Context, string) error) error {
		pos, err := parse(c.flags(cmd+" ID"), 1, 1, args)
		if err != nil {
			return err
		}
		return do(ctx, pos[0])
	}
	switch cmd {
	case "ui":
		return alone(c.ui)
	case "status":
		return alone(c.status)
	case "overview":
		return alone(c.overview)
	case "id":
		return alone(c.id)
	case "folders":
		return alone(c.folders)
	case "folder":
		return c.folderCommand(ctx, args)
	case "rescan":
		return onFolder(c.rescan)
	case "confirm-deletions":
		return c.confirmDeletions(ctx, args)
	case "conflicts":
		return onFolder(c.conflicts)
	case "resolve":
		return c.resolve(ctx, args)
	case "rotate-key":
		return onFolder(c.rotateKey)
	case "recovery-sheet":
		return c.recoverySheet(ctx, args)
	case "restore":
		return c.restore(ctx, args)
	case "pair":
		return c.pair(ctx, args)
	case "adopt":
		return c.adopt(ctx, args)
	case "join":
		return alone(c.join)
	case "dismiss":
		return c.dismiss(ctx, args)
	case "devices":
		return alone(c.devices)
	case "device":
		return c.deviceCommand(ctx, args)
	case "events":
		return c.events(ctx, args)
	case "version":
		return alone(c.version)
	}
	return fmt.Errorf("commande inconnue : %q (« %s -h » les liste)", cmd, brand.CLIName)
}

// flags starts the options of a command, named by its synopsis. All of them
// have --json: written after the command, it means the same as before it.
func (c *cli) flags(synopsis string) *flag.FlagSet {
	fs := flag.NewFlagSet(synopsis, flag.ContinueOnError)
	fs.SetOutput(io.Discard) // the caller shows errors and help
	fs.BoolVar(&c.json, "json", c.json, "")
	return fs
}

// parse reads a command's options, before, between or after its arguments,
// of which it takes from min to max. What the command would not use is
// refused, never ignored: "folder docs pause" must not answer as if it had
// paused the folder.
func parse(fs *flag.FlagSet, min, max int, args []string) ([]string, error) {
	pos, err := parseInterleaved(fs, args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return nil, err
	case err != nil:
		err = fmt.Errorf("option refusée, %w", err)
	case len(pos) < min || slices.Contains(pos, ""):
		err = errors.New("argument manquant")
	case len(pos) > max:
		err = fmt.Errorf("argument en trop, %q", pos[max])
	default:
		return pos, nil
	}
	return nil, fmt.Errorf("%w ; usage : %s %s", err, brand.CLIName, fs.Name())
}

// parseInterleaved accepts flags before, between and after positional
// arguments. After "--" everything is an argument: a file's name may start
// with a dash.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var last []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, last = args[:i], args[i+1:]
	}
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if args = fs.Args(); len(args) > 0 {
			pos, args = append(pos, args[0]), args[1:]
		}
	}
	return append(pos, last...), nil
}

// given tells whether an option was on the command line.
func given(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) { found = found || f.Name == name })
	return found
}

// ---------------------------------------------------------------- input

// read has take read what it needs of the standard input. An interruption ends
// the wait for somebody who types.
func (c *cli) read(ctx context.Context, take func(in *bufio.Reader) ([]byte, error)) ([]byte, error) {
	var b []byte
	done := make(chan error, 1)
	go func() {
		var err error
		b, err = take(bufio.NewReader(io.LimitReader(c.in, 1<<20)))
		done <- err
	}()
	select {
	case err := <-done:
		return b, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// pairingString is the string of another device, given as an argument or, for
// "-", on a line of the standard input.
func (c *cli) pairingString(ctx context.Context, arg string) (string, error) {
	if arg != "-" {
		return arg, nil
	}
	line, err := c.read(ctx, func(in *bufio.Reader) ([]byte, error) { return in.ReadBytes('\n') })
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	text := strings.TrimSpace(string(line))
	if text == "" {
		return "", errors.New("aucune chaîne sur l'entrée standard")
	}
	return text, nil
}

// terminal tells whether somebody may type what is read from r.
func terminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// ---------------------------------------------------------------- output

// output keeps the first error of what is written: the commands print without
// asking each time whether it worked, and one that wrote to a full disk must
// not end like a success.
type output struct {
	w   io.Writer
	err error
}

func (o *output) Write(b []byte) (int, error) {
	if o.err != nil {
		return 0, o.err
	}
	n, err := o.w.Write(b)
	o.err = err
	return n, err
}

// printf prints for a person. Names, paths and messages may come from
// another device, and a terminal acts on escape sequences: every text is
// filtered, so that only the format makes lines.
func printf(w io.Writer, format string, args ...any) {
	for i, a := range args {
		switch a.(type) {
		case int, int64, uint32, uint64:
		default:
			args[i] = safe.Text(fmt.Sprint(a))
		}
	}
	fmt.Fprintf(w, format, args...)
}

func (c *cli) print(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	fmt.Fprintf(c.out, "%s\n", b)
	return err
}

// call makes a request that only has to be done, and says that it was.
func (c *cli) call(ctx context.Context, method, path string, body any, done string) error {
	var res map[string]any
	if err := c.c.Do(ctx, method, path, body, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	printf(c.out, "%s\n", done)
	return nil
}

func shortID(id string) string {
	if len(id) > 7 {
		return id[:7]
	}
	return id
}

func shortIDs(ids []string) string {
	short := make([]string, len(ids))
	for i, id := range ids {
		short[i] = shortID(id)
	}
	return strings.Join(short, ", ")
}

// folderState is what a folder is doing. A paused one exchanges nothing,
// whatever state it was left in; one that does nothing is up to date only if
// it lacks nothing.
func folderState(f node.FolderStatus) string {
	switch {
	case f.Paused:
		return "suspendu"
	case f.State == engine.StateIdle && f.NeedFiles+f.NeedDeletions > 0:
		return "en attente"
	}
	return fr.Label(fr.State, string(f.State))
}

var trustLabel = map[string]string{"trusted": "de confiance", "untrusted": "non fiable"}

// ---------------------------------------------------------------- state

func (c *cli) ui(context.Context) error {
	if c.json {
		return errors.New("ui : pas de sortie JSON")
	}
	return tui.Run(c.c, os.Stdin, os.Stdout)
}

func (c *cli) version(context.Context) error {
	if c.json {
		return c.print(map[string]string{"name": brand.CLIName, "version": brand.Version})
	}
	printf(c.out, "%s %s\n", brand.CLIName, brand.Version)
	return nil
}

func (c *cli) id(ctx context.Context) error {
	var st node.Status
	if err := c.c.Do(ctx, "GET", "/status", nil, &st); err != nil {
		return err
	}
	if c.json {
		return c.print(map[string]string{"id": st.DeviceID, "name": st.Name})
	}
	printf(c.out, "%s\n", st.DeviceID)
	return nil
}

func (c *cli) status(ctx context.Context) error {
	var st node.Status
	if err := c.c.Do(ctx, "GET", "/status", nil, &st); err != nil {
		return err
	}
	if c.json {
		return c.print(st)
	}
	var fs []node.FolderStatus
	if err := c.c.Do(ctx, "GET", "/folders", nil, &fs); err != nil {
		return err
	}
	var ds []node.DeviceStatus
	if err := c.c.Do(ctx, "GET", "/devices", nil, &ds); err != nil {
		return err
	}
	paused, pending := 0, map[string]int{}
	for _, f := range fs {
		if f.Paused {
			paused++
		}
		pending[f.ID] = f.PendingDeletions
	}
	printf(c.out, "État : %s\n", fr.Label(fr.State, st.State))
	if s := fr.RestartDaemon(st.Version); s != "" {
		printf(c.out, "Démon : %s (%s)\n", st.Version, s)
	}
	printf(c.out, "Appareil : %s (%s)\n", st.Name, st.DeviceID)
	printf(c.out, "Dossiers : %d", st.Folders)
	if paused > 0 {
		printf(c.out, ", dont %d suspendu(s)", paused)
	}
	printf(c.out, ", appareils connectés : %d/%d\n", st.Connected, st.Devices)
	c.printHub(st)
	for _, o := range st.Offered {
		id := safe.ShellWord(o.ID)
		printf(c.out, "Dossier proposé par %s : %s (%s) ; %s folder add %s CHEMIN, ou folder ignore %s\n",
			shortID(o.Device), o.ID, o.Label, brand.CLIName, id, id)
	}
	if len(st.Ignored) > 0 {
		var names []string
		for _, o := range st.Ignored {
			names = append(names, o.ID+" ("+o.Label+")")
		}
		text := "Dossiers proposés ignorés : %s (%s folder add ID CHEMIN en accepte un)\n"
		if st.Untrusted {
			text = "Dossiers retirés de ce nœud : %s (%s folder add ID en reprend un)\n"
		}
		printf(c.out, text, strings.Join(names, ", "), brand.CLIName)
	}
	if len(st.Problems) == 0 {
		return nil
	}
	printf(c.out, "\nProblèmes (%d) :\n", node.CountProblems(st.Problems))
	conflicts := false
	for _, p := range st.Problems {
		source, where := "", p.Folder
		if p.Name != "" {
			where = strings.TrimPrefix(where+"/"+p.Name, "/")
		}
		if where == "" && p.Device != "" {
			where = shortID(p.Device)
		}
		if where != "" {
			where = " : " + where
		}
		if p.Source != "" {
			source = "(" + p.SourceName + ") "
		}
		printf(c.out, "  [%s] %s%s%s\n", fr.Label(fr.State, p.Level), source, fr.Label(fr.Problem, p.Kind), where)
		if p.Message != "" {
			printf(c.out, "      %s\n", p.Message)
		}
		if p.Source != "" {
			printf(c.out, "      signalé par %s (%s) le %s\n", p.SourceName, shortID(p.Source), p.Reported.Local().Format(time.DateTime))
		}
		if a := action(p, pending[p.Folder], ds); a != "" {
			printf(c.out, "      action : %s\n", a)
			if p.Kind == "restore-pending" {
				printf(c.out, "      Ce nœud n'est alors plus attendu. %s\n", fr.GiveUpNode)
			}
		}
		switch p.Action {
		case "resolve-conflict":
			conflicts = true
			if p.OriginalGone {
				printf(c.out, "      Le fichier a été supprimé depuis : il n'en reste que cette copie.\n")
			}
		case "recovery-sheet":
			printf(c.out, "      Imprimez la fiche, puis effacez le fichier. %s\n", fr.NoSheet)
		}
	}
	if conflicts {
		printf(c.out, "\n%s\n", choices)
	}
	return nil
}

// action is the command that deals with a problem, and with no other one of
// the same kind. It is made to be pasted: the folder and the file may have been
// named elsewhere.
func action(p node.Problem, pending int, ds []node.DeviceStatus) string {
	words := []string{p.Action, p.Folder}
	switch p.Action {
	case "rescan", "rotate-key":
	case "confirm-deletions":
		if pending > 0 {
			words = append(words, "--count", strconv.Itoa(pending))
		}
	case "resolve-conflict":
		return resolveCommand(p.Folder, p.Name)
	case "dismiss", "give-up-node":
		words = []string{"dismiss", p.Kind}
		if p.Folder != "" {
			words = append(words, "--folder", p.Folder)
		}
		if p.Device != "" {
			words = append(words, "--device", deviceWord(ds, p.Device))
		}
		if p.Source != "" {
			words = append(words, "--source", deviceWord(ds, p.Source))
		}
	case "recovery-sheet":
		return brand.CLIName + " recovery-sheet --output fiche.txt"
	default:
		return ""
	}
	for i, w := range words {
		words[i] = safe.ShellWord(w)
	}
	return brand.CLIName + " " + strings.Join(words, " ")
}

// resolveCommand is the command that resolves a conflict, with a word to
// replace by the choice (choices): pasted as it is, it changes nothing. A
// name that the terminal cannot show cannot be pasted either; the
// full-screen interface lists it.
func resolveCommand(folder, name string) string {
	if safe.Text(name) != name {
		return brand.CLIName + " ui"
	}
	return brand.CLIName + " resolve " + safe.ShellWord(folder) + " --keep CHOIX -- " + safe.ShellWord(name)
}

const choices = "CHOIX : original garde le fichier, conflict garde la copie, both garde les deux ; ce qui est écarté va dans la corbeille."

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
			printf(c.out, "Pivot : adresse publique %s\n", pub)
			switch {
			case h.PublicAddress == "":
			case h.SelfTest.IsZero():
				printf(c.out, "  auto-test : pas encore fait\n")
			case h.SelfTestError == "":
				printf(c.out, "  auto-test : réussi (%s)\n", at(h.SelfTest))
			default:
				printf(c.out, "  auto-test : échec (%s) : %s ; dernier succès : %s\n", at(h.SelfTest), h.SelfTestError, at(h.SelfTestOK))
			}
			printf(c.out, "  dernière connexion depuis l'extérieur : %s\n", at(h.LastExternal))
		}
		switch {
		case h.DDNS.IsZero():
		case h.DDNSError == "":
			printf(c.out, "DNS dynamique : mis à jour (%s)\n", at(h.DDNS))
		default:
			printf(c.out, "DNS dynamique : échec (%s) : %s ; dernier succès : %s\n", at(h.DDNS), h.DDNSError, at(h.DDNSOK))
		}
	}
	if st.RefusedConnections > 0 {
		printf(c.out, "Connexions refusées avant la poignée de main (limite par adresse) : %d\n", st.RefusedConnections)
	}
}

// Overview is what the desktop panel reads in one call.
type Overview struct {
	Status  node.Status         `json:"status"`
	Folders []node.FolderStatus `json:"folders"`
	Devices []node.DeviceStatus `json:"devices"`
}

func (c *cli) overview(ctx context.Context) error {
	o := Overview{Folders: []node.FolderStatus{}, Devices: []node.DeviceStatus{}}
	if err := c.c.Do(ctx, "GET", "/status", nil, &o.Status); err != nil {
		return err
	}
	if err := c.c.Do(ctx, "GET", "/folders", nil, &o.Folders); err != nil {
		return err
	}
	if err := c.c.Do(ctx, "GET", "/devices", nil, &o.Devices); err != nil {
		return err
	}
	return c.print(o)
}

func (c *cli) events(ctx context.Context, args []string) error {
	fs := c.flags("events [--follow] [--since N]")
	follow := fs.Bool("follow", false, "")
	since := fs.Int64("since", 0, "")
	if _, err := parse(fs, 0, 0, args); err != nil {
		return err
	}
	return c.c.Events(ctx, *since, *follow, func(raw []byte, e node.Event) bool {
		if c.json {
			fmt.Fprintf(c.out, "%s\n", raw)
			return c.out.err == nil
		}
		where := e.Folder
		if e.Name != "" {
			where = strings.TrimPrefix(where+"/"+e.Name, "/")
		}
		if e.Device != "" {
			where = strings.TrimPrefix(where+" "+shortID(e.Device), " ")
		}
		printf(c.out, "%d %s %-22s %s %s\n", e.ID, e.Time.Local().Format(time.TimeOnly), e.Type, where, e.Message)
		return c.out.err == nil
	})
}

func (c *cli) dismiss(ctx context.Context, args []string) error {
	fs := c.flags("dismiss TYPE [--folder ID] [--device APPAREIL] [--source APPAREIL]")
	folder := fs.String("folder", "", "")
	device := fs.String("device", "", "")
	source := fs.String("source", "", "")
	pos, err := parse(fs, 1, 1, args)
	if err != nil {
		return err
	}
	for _, d := range []struct {
		option string
		value  *string
	}{{"device", device}, {"source", source}} {
		if given(fs, d.option) {
			if *d.value, err = c.resolveDevice(ctx, *d.value); err != nil {
				return err
			}
		}
	}
	req, done := api.DismissRequest{Kind: pos[0], Folder: *folder, Device: *device, Source: *source}, ""
	if req.Kind == "restore-pending" && req.Folder == "" && req.Source == "" {
		if req.Device, done, err = c.nodeToGiveUp(ctx, req.Device); err != nil {
			return err
		}
	}
	var res map[string]int
	if err := c.c.Do(ctx, "POST", "/problems/dismiss", req, &res); err != nil {
		return err
	}
	switch {
	case c.json:
		return c.print(res)
	case done != "":
		printf(c.out, "%s\n", done)
	default:
		printf(c.out, "%d avertissement(s) effacé(s).\n", res["removed"])
	}
	return nil
}

// nodeToGiveUp finds the node that a restoration is to wait no more for: the
// one named, or the only one there is. A daemon of version 0.14.4 would give up
// all of them, if none was named. done is what to say afterwards.
func (c *cli) nodeToGiveUp(ctx context.Context, device string) (id, done string, err error) {
	var st node.Status
	if err := c.c.Do(ctx, "GET", "/status", nil, &st); err != nil {
		return "", "", err
	}
	var ds []node.DeviceStatus
	if err := c.c.Do(ctx, "GET", "/devices", nil, &ds); err != nil {
		return "", "", err
	}
	name := func(id string) string {
		for _, d := range ds {
			if d.ID == id && d.Name != "" {
				return d.Name
			}
		}
		return shortID(id)
	}
	var ids, names []string
	for _, p := range st.Problems {
		if p.Kind == "restore-pending" && p.Source == "" && (device == "" || p.Device == device) {
			ids, names = append(ids, p.Device), append(names, name(p.Device))
		}
	}
	switch {
	case len(ids) == 1:
		return ids[0], names[0] + " n'est plus attendu.", nil
	case len(ids) > 1:
		return "", "", fmt.Errorf("plusieurs nœuds sont attendus (%s) : --device APPAREIL dit lequel ne plus attendre", strings.Join(names, ", "))
	case device != "":
		return "", "", fmt.Errorf("aucune restauration n'attend %s", name(device))
	}
	return "", "", errors.New("aucune restauration n'attend de nœud")
}

// ---------------------------------------------------------------- folders

func (c *cli) folders(ctx context.Context) error {
	var fs []node.FolderStatus
	if err := c.c.Do(ctx, "GET", "/folders", nil, &fs); err != nil {
		return err
	}
	if c.json {
		return c.print(fs)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	printf(tw, "ID\tÉTAT\tFICHIERS\tTAILLE\tÀ RECEVOIR\tCHEMIN\n")
	for _, f := range fs {
		state := folderState(f)
		if n := f.ReceiveOnlyChanges; n > 0 {
			state += ", " + fr.NotSent(n)
		}
		if n := len(f.Errors) + len(f.Conflicts); n > 0 {
			state += fmt.Sprintf(" (%d problème(s))", n)
		}
		printf(tw, "%s\t%s\t%d\t%s\t%d\t%s\n", f.ID, state, f.LocalFiles, fr.Bytes(f.LocalBytes), f.NeedFiles+f.NeedDeletions, f.Path)
	}
	tw.Flush()
	return nil
}

// folderCommand shows a folder, or does what the verb before its identifier
// says.
func (c *cli) folderCommand(ctx context.Context, args []string) error {
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "add":
		return c.folderAdd(ctx, args[1:])
	case "remove", "ignore", "pause", "resume":
		pos, err := parse(c.flags("folder "+verb+" ID"), 1, 1, args[1:])
		if err != nil {
			return err
		}
		id := pos[0]
		switch verb {
		case "remove":
			return c.folderRemove(ctx, id)
		case "ignore":
			return c.call(ctx, "POST", api.Path("offered", id, "ignore"), nil,
				"Dossier ignoré ; « "+brand.CLIName+" folder add "+id+" CHEMIN » l'accepte encore (sans CHEMIN sur un nœud non fiable).")
		case "pause":
			return c.call(ctx, "POST", api.Path("folders", id, "pause"), nil, "Dossier suspendu.")
		}
		return c.call(ctx, "POST", api.Path("folders", id, "resume"), nil, "Dossier repris.")
	case "share", "unshare":
		pos, err := parse(c.flags("folder "+verb+" ID APPAREIL"), 2, 2, args[1:])
		if err != nil {
			return err
		}
		dev, err := c.resolveDevice(ctx, pos[1])
		if err != nil {
			return err
		}
		if verb == "share" {
			return c.call(ctx, "POST", api.Path("folders", pos[0], "devices"), api.ShareRequest{Device: dev}, "Dossier partagé.")
		}
		return c.call(ctx, "DELETE", api.Path("folders", pos[0], "devices", dev), nil, "Partage retiré.")
	}
	pos, err := parse(c.flags("folder [add|remove|ignore|pause|resume|share|unshare] ID"), 1, 1, args)
	if err != nil {
		return err
	}
	return c.folder(ctx, pos[0])
}

func (c *cli) folder(ctx context.Context, id string) error {
	var f node.FolderStatus
	if err := c.c.Do(ctx, "GET", api.Path("folders", id), nil, &f); err != nil {
		return err
	}
	if c.json {
		return c.print(f)
	}
	printf(c.out, "Dossier %s (%s), type %s\n", f.ID, f.Label, f.Type)
	printf(c.out, "Chemin : %s\n", f.Path)
	printf(c.out, "Partagé avec : %s\n", shortIDs(f.Devices))
	switch {
	case f.Vault != nil:
		v := f.Vault
		printf(c.out, "Coffre chiffré : %d entrées (%d suppressions), %d blocs, %s ; aucune clé ici\n",
			v.Entries, v.Deleted, v.Blocks, fr.Bytes(v.Bytes))
	case f.KeyGeneration > 0:
		printf(c.out, "Clé de dossier : génération %d\n", f.KeyGeneration)
	default:
		printf(c.out, "Clé de dossier : en attente d'un appareil de confiance\n")
	}
	for _, vp := range f.Nodes {
		printf(c.out, "Gardé par le nœud non fiable %s", shortID(vp.Device.String()))
		if vp.Tampered > 0 {
			printf(c.out, " ; %d altération(s) détectée(s), dernière : %s", vp.Tampered, vp.LastTamper)
		}
		if vp.Unreadable > 0 {
			printf(c.out, " ; %d entrée(s) scellée(s) avec une clé absente ici", vp.Unreadable)
		}
		if vp.KeyRetired {
			printf(c.out, " ; refuse la clé courante de cet appareil")
		}
		printf(c.out, "\n")
	}
	printf(c.out, "État : %s", folderState(f))
	if f.Error != "" {
		printf(c.out, " (%s)", f.Error)
	}
	printf(c.out, "\n")
	printf(c.out, "Local : %d fichiers, %d dossiers, %s\n", f.LocalFiles, f.LocalDirectories, fr.Bytes(f.LocalBytes))
	printf(c.out, "À recevoir : %d fichiers (%s), %d suppressions\n", f.NeedFiles, fr.Bytes(f.NeedBytes), f.NeedDeletions)
	if n := f.ReceiveOnlyChanges; n > 0 {
		printf(c.out, "%s\n", fr.LocalChanges(n))
	}
	if f.PendingDeletions > 0 {
		printf(c.out, "Suppression massive en attente : %d fichiers ; %s\n", f.PendingDeletions,
			action(node.Problem{Action: "confirm-deletions", Folder: f.ID}, f.PendingDeletions, nil))
	}
	if !f.LastScan.IsZero() {
		printf(c.out, "Dernier scan : %s\n", f.LastScan.Local().Format(time.DateTime))
	}
	for _, id := range slices.Sorted(maps.Keys(f.Waiting)) {
		printf(c.out, "En attente de %s : %d éléments\n", shortID(id), f.Waiting[id])
	}
	for _, e := range f.Errors {
		printf(c.out, "Erreur : %s (%s)\n", e.Name, e.Message)
	}
	for _, cf := range f.Conflicts {
		printf(c.out, "Conflit : %s\n", cf)
	}
	return nil
}

// folderRemove removes a folder. What an untrusted node kept of it stays on its
// disk, and the devices that share it go on offering it: the answer says that
// the node does not take it back by itself, and what does.
func (c *cli) folderRemove(ctx context.Context, id string) error {
	var res map[string]any
	if err := c.c.Do(ctx, "DELETE", api.Path("folders", id), nil, &res); err != nil {
		return err
	}
	switch {
	case c.json:
		return c.print(res)
	case res["ignored"] == true:
		printf(c.out, "Dossier retiré ; ses copies chiffrées sont conservées. Ce nœud ne le reprend pas de lui-même : « %s folder add %s » le garde de nouveau.\n",
			brand.CLIName, safe.ShellWord(id))
	default:
		printf(c.out, "Dossier retiré ; ses fichiers sont conservés.\n")
	}
	return nil
}

// canKeep tells whether this is an untrusted node that knows the folder and
// does not keep it: it was removed there, or is only offered by a device
// restored from a sheet.
func canKeep(st node.Status, id string) bool {
	return st.Untrusted && (slices.ContainsFunc(st.Ignored, func(o config.IgnoredFolder) bool { return o.ID == id }) ||
		slices.ContainsFunc(st.Offered, func(o model.OfferedFolder) bool { return o.ID == id }))
}

func (c *cli) folderAdd(ctx context.Context, args []string) error {
	fs := c.flags("folder add ID CHEMIN [--type T] [--label L] [--device ID]... [--ignore MOTIF]...")
	typ := fs.String("type", "sendreceive", "")
	label := fs.String("label", "", "")
	var devices, ignore multi
	fs.Var(&devices, "device", "")
	fs.Var(&ignore, "ignore", "")
	pos, err := parse(fs, 1, 2, args)
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		// Only a vault needs no path.
		var st node.Status
		if id := pos[0]; fs.NFlag() == 0 && c.c.Do(ctx, "GET", "/status", nil, &st) == nil && canKeep(st, id) {
			return c.call(ctx, "POST", "/folders", api.FolderRequest{ID: id, Type: engine.Vault.String()},
				fmt.Sprintf("Dossier %s gardé ici, chiffré.", id))
		}
		_, err := parse(fs, 2, 2, pos)
		return err
	}
	path, err := fullPath(pos[1])
	if err != nil {
		return err
	}
	for i, d := range devices {
		if devices[i], err = c.resolveDevice(ctx, d); err != nil {
			return err
		}
	}
	return c.call(ctx, "POST", "/folders",
		api.FolderRequest{ID: pos[0], Label: *label, Path: path, Type: *typ, Devices: devices, Ignore: ignore},
		fmt.Sprintf("Dossier %s ajouté (%s).", pos[0], path))
}

// fullPath is the path the daemon needs for one typed here, which may start
// from the directory this command runs in.
func fullPath(p string) (string, error) {
	if !strings.HasPrefix(p, "~") {
		abs, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		p = abs
	}
	return config.ExpandPath(p)
}

// needsAPI refuses a daemon from before an API version (node.APIVersion), which
// would take the request to come for something else. An update leaves the
// daemon running.
func (c *cli) needsAPI(ctx context.Context, version int) error {
	var st node.Status
	if err := c.c.Do(ctx, "GET", "/status", nil, &st); err != nil {
		return err
	}
	if st.API < version {
		return errors.New(fr.OlderDaemon)
	}
	return nil
}

func (c *cli) rescan(ctx context.Context, folder string) error {
	return c.call(ctx, "POST", api.Path("folders", folder, "rescan"), nil, "Rescan demandé.")
}

// confirmDeletions sends the number of deletions that are confirmed, the one
// shown by "status" or, failing that, the current one: the daemon refuses if
// more have come since.
func (c *cli) confirmDeletions(ctx context.Context, args []string) error {
	fs := c.flags("confirm-deletions ID [--count N]")
	count := fs.Uint("count", 0, "")
	pos, err := parse(fs, 1, 1, args)
	if err != nil {
		return err
	}
	if err := c.needsAPI(ctx, 1); err != nil {
		return err
	}
	if *count == 0 {
		var f node.FolderStatus
		if err := c.c.Do(ctx, "GET", api.Path("folders", pos[0]), nil, &f); err != nil {
			return err
		}
		if f.PendingDeletions == 0 {
			return fmt.Errorf("aucune suppression n'attend de confirmation dans %s", pos[0])
		}
		*count = uint(f.PendingDeletions)
	}
	return c.call(ctx, "POST", api.Path("folders", pos[0], "confirm-deletions"), api.ConfirmRequest{Count: int(*count)},
		fmt.Sprintf("Suppressions confirmées : %d au plus.", *count))
}

func (c *cli) rotateKey(ctx context.Context, folder string) error {
	var res map[string]uint32
	if err := c.c.Do(ctx, "POST", api.Path("folders", folder, "rotate-key"), nil, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	printf(c.out, "Nouvelle clé du dossier %s : génération %d.\n", folder, res["generation"])
	return nil
}

func (c *cli) conflicts(ctx context.Context, folder string) error {
	var list []node.Conflict
	if err := c.c.Do(ctx, "GET", api.Path("folders", folder, "conflicts"), nil, &list); err != nil {
		return err
	}
	if c.json {
		return c.print(list)
	}
	if len(list) == 0 {
		printf(c.out, "Aucun conflit.\n")
		return nil
	}
	when := func(t time.Time) string { return t.Local().Format(time.DateTime) }
	for _, k := range list {
		printf(c.out, "%s\n", k.Original)
		switch {
		case k.OriginalExists:
			printf(c.out, "  fichier : %s, %s, par %s\n", fr.Bytes(k.OriginalSize), when(k.OriginalModified), k.OriginalBy)
		case k.OriginalGone:
			printf(c.out, "  fichier : supprimé depuis\n")
		default:
			printf(c.out, "  fichier : absent de cet appareil\n")
		}
		printf(c.out, "  copie   : %s, %s, par %s\n", fr.Bytes(k.Size), when(k.Modified), k.By)
		printf(c.out, "  %s\n", resolveCommand(folder, k.Name))
	}
	printf(c.out, "\n%s\n", choices)
	return nil
}

func (c *cli) resolve(ctx context.Context, args []string) error {
	fs := c.flags("resolve ID --keep original|conflict|both -- NOM")
	keep := fs.String("keep", "", "")
	pos, err := parse(fs, 2, 2, args)
	if err != nil {
		return err
	}
	switch *keep {
	case engine.KeepOriginal, engine.KeepConflict, engine.KeepBoth:
	default:
		return errors.New("--keep CHOIX manque ou n'est pas reconnu ; " + choices)
	}
	var res map[string]string
	if err := c.c.Do(ctx, "POST", "/conflicts/resolve", api.ResolveRequest{Folder: pos[0], Name: pos[1], Keep: *keep}, &res); err != nil {
		return err
	}
	switch {
	case c.json:
		return c.print(res)
	case *keep == engine.KeepBoth:
		printf(c.out, "Conflit résolu : les deux versions sont gardées. La copie s'appelle maintenant %s.\n", res["kept"])
	default:
		printf(c.out, "Conflit résolu : %s conservé ; ce qui est écarté est dans la corbeille.\n", res["kept"])
	}
	return nil
}

// ---------------------------------------------------------------- devices

func (c *cli) devices(ctx context.Context) error {
	var ds []node.DeviceStatus
	if err := c.c.Do(ctx, "GET", "/devices", nil, &ds); err != nil {
		return err
	}
	if c.json {
		return c.print(ds)
	}
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	printf(tw, "ID\tNOM\tCONFIANCE\tÉTAT\tDERNIER CONTACT\tINTRODUIT PAR\n")
	for _, d := range ds {
		state := "déconnecté"
		if d.Connected {
			state = "connecté (" + d.Address + ")"
		}
		if d.Problem != "" {
			state += " : " + d.Problem
		}
		seen := "jamais"
		if !d.LastSeen.IsZero() {
			seen = d.LastSeen.Local().Format(time.DateTime)
		}
		if v := d.SeenVia; v != nil && v.Name != "" {
			// Seen through another device of the group (D64).
			seen = v.At.Local().Format(time.DateTime) + " via " + v.Name
		}
		by := "-"
		if d.IntroducedBy != "" {
			by = shortID(d.IntroducedBy)
		}
		printf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", shortID(d.ID), d.Name, trustLabel[d.Trust], state, seen, by)
	}
	tw.Flush()
	return nil
}

func (c *cli) deviceCommand(ctx context.Context, args []string) error {
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "add":
		return c.deviceAdd(ctx, args[1:])
	case "remove":
		pos, err := parse(c.flags("device remove APPAREIL"), 1, 1, args[1:])
		if err != nil {
			return err
		}
		dev, err := c.resolveDevice(ctx, pos[0])
		if err != nil {
			return err
		}
		here, err := c.listed(ctx, dev)
		if err != nil {
			return err
		}
		done := "Appareil révoqué ; la révocation est transmise aux autres appareils."
		if !here {
			done = "Cet appareil n'est pas connu ici : sa révocation est signée, et transmise à ceux qui le connaissent. " +
				"Vérifiez sur l'un d'eux qu'il n'est plus dans la liste : un identifiant mal copié ne retire personne."
		}
		return c.deviceRemove(ctx, dev, pos[0], done)
	}
	if _, err := parse(c.flags("device add|remove APPAREIL"), 0, 0, args); err != nil {
		return err
	}
	return errors.New("device : add ou remove")
}

// deviceRemove removes a device. done is what to say, unless the state that the
// daemon gives then tells that the device is gone from this one only.
func (c *cli) deviceRemove(ctx context.Context, id, name, done string) error {
	var res map[string]any
	if err := c.c.Do(ctx, "DELETE", api.Path("devices", id), nil, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	var st node.Status
	if err := c.c.Do(ctx, "GET", "/status", nil, &st); err != nil {
		// It is removed all the same.
		done = name + " est retiré d'ici. Le démon ne dit pas si le groupe le suit : " + err.Error()
	} else if why := fr.HereOnly(st, id); why != "" {
		done = name + " est retiré d'ici seulement. " + why
	}
	printf(c.out, "%s\n", done)
	return nil
}

// deviceAdd declares a device, or changes one that is known: only what was
// given is sent, and the daemon keeps the rest. Its trust above all, which
// decides whether it receives the folder keys.
func (c *cli) deviceAdd(ctx context.Context, args []string) error {
	fs := c.flags("device add ID [--name N] [--addr HÔTE:PORT]... [--trust trusted|untrusted]")
	name := fs.String("name", "", "")
	trust := fs.String("trust", "", "")
	var addrs multi
	fs.Var(&addrs, "addr", "")
	pos, err := parse(fs, 1, 1, args)
	if err != nil {
		return err
	}
	known, err := c.listed(ctx, pos[0])
	if err != nil {
		return err
	}
	if known {
		if err := c.needsAPI(ctx, 1); err != nil {
			return err
		}
	}
	return c.call(ctx, "POST", "/devices", api.DeviceRequest{ID: pos[0], Name: *name, Addresses: addrs, Trust: *trust}, "Appareil enregistré.")
}

// listed tells whether the daemon knows the device that has this full ID.
func (c *cli) listed(ctx context.Context, id string) (bool, error) {
	var ds []node.DeviceStatus
	if err := c.c.Do(ctx, "GET", "/devices", nil, &ds); err != nil {
		return false, err
	}
	dev, err := identity.ParseDeviceID(id)
	return err == nil && slices.ContainsFunc(ds, func(d node.DeviceStatus) bool { return d.ID == dev.String() }), nil
}

// resolveDevice accepts a full ID, the beginning of an ID or a device name.
func (c *cli) resolveDevice(ctx context.Context, s string) (string, error) {
	if strings.TrimSpace(s) == "" {
		// A device may have no name: an empty word, such as an unset
		// variable in a script, must not designate it.
		return "", errors.New("appareil manquant : identifiant, début d'identifiant ou nom")
	}
	if _, err := identity.ParseDeviceID(s); err == nil {
		return s, nil
	}
	var ds []node.DeviceStatus
	if err := c.c.Do(ctx, "GET", "/devices", nil, &ds); err != nil {
		return "", err
	}
	match := designated(ds, s)
	switch len(match) {
	case 0:
		return "", fmt.Errorf("aucun appareil ne correspond à %q", s)
	case 1:
		return match[0], nil
	}
	return "", fmt.Errorf("%q désigne plusieurs appareils", s)
}

// designated lists the devices that a word names: by their name, or by the
// beginning of their ID.
func designated(ds []node.DeviceStatus, s string) (ids []string) {
	up := strings.ToUpper(strings.ReplaceAll(s, "-", ""))
	for _, d := range ds {
		if strings.EqualFold(d.Name, s) || (len(up) >= 4 && strings.HasPrefix(strings.ReplaceAll(d.ID, "-", ""), up)) {
			ids = append(ids, d.ID)
		}
	}
	return ids
}

// deviceWord is how a command to paste names a device: in short if that names
// it and no other one, else by its full ID.
func deviceWord(ds []node.DeviceStatus, id string) string {
	if short := shortID(id); slices.Equal(designated(ds, short), []string{id}) {
		return short
	}
	return id
}

// ---------------------------------------------------------------- pairing

// pair shows a code for a new device, or enters the group of the device that
// showed a string.
func (c *cli) pair(ctx context.Context, args []string) error {
	fs := c.flags("pair [--trust trusted|untrusted] [--folder ID]..., pair CHAÎNE|- ou pair cancel")
	trust := fs.String("trust", "trusted", "")
	var folders multi
	fs.Var(&folders, "folder", "")
	pos, err := parse(fs, 0, 1, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return c.showPairing(ctx, api.PairingRequest{Kind: string(pairing.KindPair), Trust: *trust, Folders: folders})
	}
	if given(fs, "trust") || given(fs, "folder") {
		// Whoever shows the code chooses what it grants, and is trusted by
		// the one that uses it: ignoring the options would give a server
		// meant to be untrusted the folders in clear text.
		return fmt.Errorf("--trust et --folder ne valent que pour un code créé ici : avec CHAÎNE, cet appareil entre dans le groupe de celui qui l'a affichée, et lui fait confiance ; "+
			"pour un nœud non fiable, lancez « %[1]s join » sur ce nœud, puis « %[1]s adopt CHAÎNE --trust untrusted » ici", brand.CLIName)
	}
	if pos[0] == "cancel" {
		return c.call(ctx, "DELETE", "/pairing", nil, "Jetons d'appairage annulés.")
	}
	text, err := c.pairingString(ctx, pos[0])
	if err != nil {
		return err
	}
	if p, err := pairing.Parse(text); err == nil && p.Kind != pairing.KindPair {
		return fmt.Errorf("cette chaîne vient d'un appareil à adopter : « %s adopt CHAÎNE », avec --trust untrusted s'il ne doit pas lire les dossiers", brand.CLIName)
	}
	return c.usePairing(ctx, "/pairing/use", api.PairingUseRequest{Payload: text})
}

// adopt brings into the group the device that showed a string, which is asked
// for if it is not given. Without --trust, a new device is trusted and a known
// one stays what it is: the daemon knows which it is.
func (c *cli) adopt(ctx context.Context, args []string) error {
	fs := c.flags("adopt [CHAÎNE|-] [--trust trusted|untrusted] [--folder ID]...")
	trust := fs.String("trust", "", "")
	var folders multi
	fs.Var(&folders, "folder", "")
	min := 1
	if terminal(c.in) {
		min = 0
	}
	pos, err := parse(fs, min, 1, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		printf(c.notes, "Chaîne affichée par l'appareil à adopter : ")
		pos = []string{"-"}
	}
	text, err := c.pairingString(ctx, pos[0])
	if err != nil {
		return err
	}
	if p, err := pairing.Parse(text); err == nil && p.Kind != pairing.KindJoin {
		return fmt.Errorf("cette chaîne vient d'un membre d'un groupe : « %[1]s pair CHAÎNE » y fait entrer cet appareil ; pour adopter un appareil, lancez « %[1]s join » dessus", brand.CLIName)
	}
	return c.usePairing(ctx, "/pairing/adopt", api.PairingUseRequest{Payload: text, Trust: *trust, Folders: folders})
}

func (c *cli) usePairing(ctx context.Context, path string, req api.PairingUseRequest) error {
	var res node.PairResult
	if err := c.c.Do(ctx, "POST", path, req, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	who := fmt.Sprintf("%s (%s)", res.Name, shortID(res.Device))
	switch {
	case res.Already:
		printf(c.out, "%s est déjà appairé, %s ici.\n", who, trustLabel[res.Trust])
	case res.SelfTrust != "":
		printf(c.out, "Appairé avec %s, %s ici. Cet appareil est %s pour le groupe.\n", who, trustLabel[res.Trust], trustLabel[res.SelfTrust])
	default:
		printf(c.out, "%s adopté, %s.\n", who, trustLabel[res.Trust])
	}
	return nil
}

func (c *cli) join(ctx context.Context) error {
	return c.showPairing(ctx, api.PairingRequest{Kind: string(pairing.KindJoin)})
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
	printf(c.out, "\n%s\n\n", offer.Payload)
	until := offer.Expires.Local().Format(time.TimeOnly)
	if offer.Kind == pairing.KindJoin {
		printf(c.out, "Sur un appareil déjà dans le groupe : %s adopt '<chaîne ci-dessus>' (valable jusqu'à %s).\n", brand.CLIName, until)
	} else {
		printf(c.out, "Sur le nouvel appareil : scanner le code, ou %s pair '<chaîne ci-dessus>' (valable jusqu'à %s, usage unique).\n", brand.CLIName, until)
	}
	return nil
}

// ---------------------------------------------------------------- recovery

// recoverySheet makes a sheet and shows it, or writes it to a file. The file is
// made first: when it cannot be, no sheet is made that nobody has, and that
// would no longer be asked for.
func (c *cli) recoverySheet(ctx context.Context, args []string) error {
	fs := c.flags("recovery-sheet [--output FICHIER]")
	file := fs.String("output", "", "")
	if _, err := parse(fs, 0, 0, args); err != nil {
		return err
	}
	var sh node.RecoverySheet
	write := func(w *output) error {
		if err := c.c.Do(ctx, "POST", "/recovery-sheet", nil, &sh); err != nil {
			return err
		}
		if c.json {
			c.print(sh)
		} else {
			printSheet(w, sh)
		}
		return cutShort(w.err)
	}
	if given(fs, "output") {
		path, err := c.sheetFile(ctx, *file)
		if err != nil {
			return err
		}
		if err := sheetToFile(path, write); err != nil {
			return err
		}
		printf(c.out, "Fiche de secours écrite dans %s\n", path)
		printf(c.out, "Imprimez-la et rangez-la hors ligne, puis effacez ce fichier : qui le lit peut lire vos dossiers.\n")
	} else if err := write(c.out); err != nil {
		return err
	}
	if sh.Connected != nil && len(sh.Connected) == 0 && !c.json {
		printf(c.notes, "%s\n", fr.SheetUnreceived)
	}
	return nil
}

// cutShort is the error of a sheet that was not written whole, if err is one.
func cutShort(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("la fiche n'a pas été écrite en entier, recommencez : %w", err)
}

// printSheet writes what is printed: the sheet, and what to do with it.
func printSheet(w io.Writer, sh node.RecoverySheet) {
	printf(w, "Fiche de secours créée le %s\n", sh.Created.Local().Format("2006-01-02 15:04"))
	printf(w, "Dossiers : %s\n", strings.Join(sh.Folders, ", "))
	printf(w, "Nœuds non fiables : %s\n\n", strings.Join(sh.Nodes, ", "))
	printf(w, "Imprimez cette fiche et rangez-la hors ligne. Avec elle et un de ces nœuds, un nouvel\n")
	printf(w, "appareil restaure ces dossiers : %s restore FICHIER DOSSIER.\n", brand.CLIName)
	printf(w, "%s\n", fr.NoSheet)
	printf(w, "Qui la lit peut lire ces dossiers. Elle ne couvre pas les clés renouvelées après sa création.\n\n")
	fmt.Fprintf(w, "%s%s\n", vault.SheetLayout(sh.Text), fr.SheetEnd)
	if sh.QR != nil {
		fmt.Fprintf(w, "\n%s", sh.QR.Terminal())
	}
}

// sheetFile is the full path of a file to write a sheet to. One in a
// synchronized folder would go to the other devices, whose trash keeps it long
// after it is deleted here.
func (c *cli) sheetFile(ctx context.Context, file string) (string, error) {
	switch {
	case file == "":
		return "", errors.New("--output : il manque le nom du fichier")
	case c.json:
		return "", errors.New("--output écrit la fiche à imprimer : pas de sortie JSON avec cette option")
	}
	path, err := fullPath(file)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	var list []node.FolderStatus
	if err := c.c.Do(ctx, "GET", "/folders", nil, &list); err != nil {
		return "", err
	}
	for {
		at, err := os.Stat(dir)
		if err != nil {
			return "", err
		}
		for _, f := range list {
			if root, err := os.Stat(f.Path); err == nil && os.SameFile(at, root) {
				return "", fmt.Errorf("%s est dans le dossier synchronisé %s : la fiche partirait sur vos autres appareils, et resterait dans leur corbeille ; choisissez un autre endroit", path, f.ID)
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return path, nil
		}
		dir = up
	}
}

// sheetToFile makes a private file, which must not exist yet, for write to put a
// sheet in. If that fails the file goes away: half a sheet must not pass for a
// whole one.
func sheetToFile(path string, write func(*output) error) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s existe déjà : choisissez un autre nom", path)
	}
	if err != nil {
		return err
	}
	made, err := f.Stat()
	if err == nil {
		err = write(&output{w: f})
	}
	if err = cmp.Or(err, cutShort(cmp.Or(f.Sync(), f.Close()))); err == nil {
		return nil
	}
	// Nothing else is ever deleted: another file may have come in its place.
	if now, gone := os.Lstat(path); gone == nil && os.SameFile(made, now) {
		err = errors.Join(err, os.Remove(path))
	}
	return err
}

func (c *cli) restore(ctx context.Context, args []string) error {
	pos, err := parse(c.flags("restore FICHIER|- DOSSIER"), 2, 2, args)
	if err != nil {
		return err
	}
	var b []byte
	if pos[0] == "-" {
		b, err = c.read(ctx, func(in *bufio.Reader) ([]byte, error) { return io.ReadAll(in) })
	} else {
		b, err = os.ReadFile(pos[0])
	}
	if err != nil {
		return err
	}
	dir, err := fullPath(pos[1])
	if err != nil {
		return err
	}
	// Only the sheet counts, whose text is plain ASCII, and not in which
	// encoding the file around it was saved.
	sheet := strings.ToValidUTF8(string(b), "?")
	var res node.RestoreResult
	if err := c.c.Do(ctx, "POST", "/restore", api.RestoreRequest{Sheet: sheet, Dir: dir}, &res); err != nil {
		return err
	}
	if c.json {
		return c.print(res)
	}
	printf(c.out, "Restauration commencée ; les fichiers arrivent à mesure que les nœuds les envoient :\n")
	for _, id := range slices.Sorted(maps.Keys(res.Folders)) {
		printf(c.out, "  %s -> %s\n", id, res.Folders[id])
	}
	c.restoreNotes(res)
	printf(c.out, "Suivi : %s status\n", brand.CLIName)
	return nil
}

// restoreNotes tells which folders a restoration left where they are, and
// what is to be known of the sheet.
func (c *cli) restoreNotes(res node.RestoreResult) {
	for _, id := range res.Present {
		printf(c.out, "  %s : déjà sur cet appareil, laissé où il est\n", id)
	}
	for _, w := range res.Warnings {
		printf(c.out, "Attention : %s\n", cmp.Or(fr.RestoreWarning[w], w))
	}
}
